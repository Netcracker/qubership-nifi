package service

import (
	"context"
	"errors"
	"net/http"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
)

// FlowGitProvider adds regular file and commit operations to [GitProvider].
type FlowGitProvider interface {
	GitProvider
	// ReadFile returns the contents and metadata of a regular file at a commit.
	ReadFile(context.Context, string, string, string) (entity.GitFile, error)
	// FileMetadata returns file identifiers without requiring the file contents.
	FileMetadata(context.Context, string, string, string) (entity.GitFile, error)
	// FileVersion returns the latest commit that changed the file at the given revision.
	FileVersion(context.Context, string, string, string, entity.GitFile) (string, error)
	// WriteFile creates a file when previous metadata is nil, or updates it using that metadata.
	WriteFile(context.Context, string, string, string, string, []byte, *entity.GitFile) (entity.GitCommit, error)
	// IsAncestor reports whether the ancestor commit is reachable from the descendant.
	IsAncestor(context.Context, string, string, string) (bool, error)
}

// Flows imports snapshots into namespace branches in a configured repository.
type Flows struct {
	providerName string
	repository   string
	git          FlowGitProvider
}

type flowImportResult struct {
	response     entity.FlowImportResponse
	verifiedHead string
	stopError    error
}

// NewFlows binds imports to the specified Git provider and repository.
func NewFlows(provider, repository string, git FlowGitProvider) Flows {
	return Flows{providerName: provider, repository: repository, git: git}
}

// Import resolves child references at the target branch head and commits the snapshot if it differs.
func (s Flows) Import(ctx context.Context, request entity.FlowImportRequest) (entity.FlowImportResponse, error) {
	if !entity.ValidNamespace(request.Namespace) || !entity.ValidFlowSegment(request.BucketName) ||
		!entity.ValidFlowName(request.FlowName) || request.Flow == nil {
		return entity.FlowImportResponse{}, entity.ErrInvalidFlowRequest
	}
	target := entity.FlowImportResponse{
		Provider: s.providerName, Repository: s.repository,
		BranchName: "nifi-" + request.Namespace, Path: entity.FlowPath(request.BucketName, request.FlowName),
	}
	if err := visitCoordinates(request.Flow, func(fields map[string]any) error {
		_, err := parseCoordinates(fields)
		return err
	}); err != nil {
		return entity.FlowImportResponse{}, err
	}
	original, err := encodeFlow(request.Flow)
	if err != nil {
		return entity.FlowImportResponse{}, entity.ErrInvalidFlowFile
	}
	head, err := s.checkImportTarget(ctx, target)
	if err != nil {
		return entity.FlowImportResponse{}, err
	}
	result, err := s.importFlow(ctx, target, original, head, nil)
	return result.response, err
}

// checkImportTarget verifies the repository and returns the head of the target branch.
func (s Flows) checkImportTarget(ctx context.Context, target entity.FlowImportResponse) (string, error) {
	if err := s.git.CheckRepository(ctx, target.Repository); err != nil {
		if errors.Is(err, entity.ErrGitNotFound) {
			err = entity.ErrRepositoryNotFound
		}
		return "", err
	}
	return s.targetHead(ctx, target)
}

// importFlow imports a validated flow, retrying against a newer verified head when necessary.
// batchVersions contains every flow in the archive and its confirmed SHA, or an empty string until confirmed.
func (s Flows) importFlow(ctx context.Context, target entity.FlowImportResponse, original []byte, head string, batchVersions map[string]string) (flowImportResult, error) {
	for attempt := 0; attempt < 3; attempt++ {
		result, retry, err := s.importAtHead(ctx, target, original, head, batchVersions)
		if !retry {
			return result, err
		}
		head = result.verifiedHead
	}
	return flowImportResult{verifiedHead: head}, entity.ErrGitProvider
}

// importAtHead returns the latest verified head and whether a new import attempt is needed.
func (s Flows) importAtHead(ctx context.Context, target entity.FlowImportResponse, original []byte, head string, batchVersions map[string]string) (flowImportResult, bool, error) {
	result := flowImportResult{verifiedHead: head}
	flow, err := entity.DecodeFlow(original)
	if err != nil {
		return result, false, err
	}
	if err := s.resolveChildren(ctx, target, head, flow, batchVersions); err != nil {
		return result, false, snapshotReadError(err)
	}

	previous, err := s.git.ReadFile(ctx, target.Repository, head, target.Path)
	var current *entity.GitFile
	switch {
	case err == nil:
		if flowMatches(previous.Content, flow, target.Path) {
			version, err := s.git.FileVersion(ctx, target.Repository, head, target.Path, previous)
			if err != nil {
				return result, false, snapshotReadError(err)
			}
			verifiedHead, err := s.confirmBranchContains(ctx, target, head)
			if err != nil {
				result.stopError = err
				return result, false, err
			}
			target.CommitSHA = version
			result.response = target
			result.verifiedHead = verifiedHead
			return result, false, nil
		}
		current = &previous
	case !errors.Is(err, entity.ErrGitNotFound):
		return result, false, snapshotReadError(err)
	}

	message := prepareFlowForWrite(flow, target.Path)
	data, err := encodeFlow(flow)
	if err != nil {
		return result, false, err
	}
	latest, err := s.snapshotHead(ctx, target)
	if err != nil {
		result.stopError = err
		return result, false, err
	}
	if latest != head {
		if err := s.requireAncestor(ctx, target.Repository, head, latest); err != nil {
			result.stopError = err
			return result, false, err
		}
		result.verifiedHead = latest
		return result, true, nil
	}

	if err := ctx.Err(); err != nil {
		return result, false, err
	}
	commit, err := s.git.WriteFile(ctx, target.Repository, target.BranchName, target.Path, message, data, current)
	if err == nil && entity.ValidGitSHA(commit.SHA) && commit.SHA != head {
		if commit.ParentSHA != head {
			if err := s.requireAncestor(ctx, target.Repository, head, commit.SHA); err != nil {
				result.stopError = err
				return result, false, unverifiedAcknowledgedWrite(err)
			}
		}
		verifiedHead, err := s.confirmBranchContains(ctx, target, commit.SHA)
		if err != nil {
			result.stopError = err
			return result, false, unverifiedAcknowledgedWrite(err)
		}
		target.CommitSHA = commit.SHA
		target.CommitCreated = true
		result.response = target
		result.verifiedHead = verifiedHead
		return result, false, nil
	}
	if err == nil {
		err = entity.ErrGitProvider
	}
	var notSent *entity.GitRequestNotSentError
	if terminalGitError(err) || errors.As(err, &notSent) || errors.Is(err, entity.ErrTargetPathConflict) {
		return result, false, err
	}
	definitiveRejection := definitiveWriteRejection(err)
	if ctxErr := ctx.Err(); ctxErr != nil {
		if definitiveRejection {
			return result, false, err
		}
		return result, false, &entity.UnconfirmedFlowWriteError{Cause: ctxErr}
	}
	result, retry, confirmationErr := s.confirmWrite(ctx, target, head, flow, err)
	if confirmationErr != nil && !definitiveRejection {
		confirmationErr = &entity.UnconfirmedFlowWriteError{Cause: confirmationErr}
	}
	return result, retry, confirmationErr
}

func unverifiedAcknowledgedWrite(err error) error {
	if errors.Is(err, entity.ErrTargetBranchChanged) {
		return err
	}
	return &entity.UnconfirmedFlowWriteError{Cause: err}
}

func (s Flows) targetHead(ctx context.Context, target entity.FlowImportResponse) (string, error) {
	head, err := s.git.BranchSHA(ctx, target.Repository, target.BranchName)
	if errors.Is(err, entity.ErrGitNotFound) {
		return "", entity.ErrTargetBranchNotFound
	}
	return head, err
}

func terminalGitError(err error) bool {
	var authError *entity.GitAuthenticationError
	var permissionError *entity.GitPermissionError
	return errors.As(err, &authError) || errors.As(err, &permissionError) ||
		errors.Is(err, entity.ErrGitRateLimited)
}

func rejectedWrite(err error) bool {
	var status *entity.GitHTTPError
	return errors.As(err, &status) && (status.Status == http.StatusConflict ||
		status.Status == http.StatusBadRequest || status.Status == http.StatusUnprocessableEntity)
}

func definitiveWriteRejection(err error) bool {
	var status *entity.GitHTTPError
	// A request timeout or a proxy's client-closed-request response leaves the outcome uncertain.
	return errors.Is(err, entity.ErrGitNotFound) || (errors.As(err, &status) &&
		status.Status/100 == 4 && status.Status != http.StatusRequestTimeout && status.Status != 499)
}

// confirmWrite checks whether a failed write already produced the desired snapshot or can be retried.
func (s Flows) confirmWrite(ctx context.Context, target entity.FlowImportResponse, previousHead string, flow map[string]any, failure error) (flowImportResult, bool, error) {
	result := flowImportResult{verifiedHead: previousHead}
	head, err := s.snapshotHead(ctx, target)
	if err != nil {
		result.stopError = err
		if errors.Is(err, entity.ErrTargetBranchChanged) || terminalGitError(err) {
			return result, false, err
		}
		if definitiveWriteRejection(failure) {
			return result, false, err
		}
		return result, false, failure
	}
	if head == previousHead {
		return result, false, failure
	}
	if err := s.requireAncestor(ctx, target.Repository, previousHead, head); err != nil {
		result.stopError = err
		return result, false, err
	}
	result.verifiedHead = head

	file, err := s.git.ReadFile(ctx, target.Repository, head, target.Path)
	if err == nil && flowMatches(file.Content, flow, target.Path) {
		version, err := s.git.FileVersion(ctx, target.Repository, head, target.Path, file)
		if err != nil {
			return result, false, snapshotReadError(err)
		}
		verifiedHead, err := s.confirmBranchContains(ctx, target, head)
		if err != nil {
			result.stopError = err
			return result, false, err
		}
		target.CommitSHA = version
		result.response = target
		result.verifiedHead = verifiedHead
		return result, false, nil
	}
	if terminalGitError(err) || errors.Is(err, entity.ErrGitReferenceNotFound) {
		return result, false, snapshotReadError(err)
	}
	if rejectedWrite(failure) {
		if errors.Is(err, entity.ErrTargetPathConflict) {
			return result, false, err
		}
		if err == nil || errors.Is(err, entity.ErrGitNotFound) {
			return result, true, nil
		}
	}
	return result, false, failure
}

func (s Flows) snapshotHead(ctx context.Context, target entity.FlowImportResponse) (string, error) {
	head, err := s.targetHead(ctx, target)
	if errors.Is(err, entity.ErrTargetBranchNotFound) {
		return "", entity.ErrTargetBranchChanged
	}
	return head, err
}

func (s Flows) confirmBranchContains(ctx context.Context, target entity.FlowImportResponse, commit string) (string, error) {
	head, err := s.snapshotHead(ctx, target)
	if err != nil {
		return "", err
	}
	if err := s.requireAncestor(ctx, target.Repository, commit, head); err != nil {
		return "", err
	}
	return head, nil
}

func (s Flows) requireAncestor(ctx context.Context, repository, ancestor, descendant string) error {
	if ancestor == descendant {
		return nil
	}
	reachable, err := s.git.IsAncestor(ctx, repository, ancestor, descendant)
	if err != nil {
		return err
	}
	if !reachable {
		return entity.ErrTargetBranchChanged
	}
	return nil
}

func snapshotReadError(err error) error {
	if errors.Is(err, entity.ErrGitReferenceNotFound) {
		return entity.ErrTargetBranchChanged
	}
	return err
}
