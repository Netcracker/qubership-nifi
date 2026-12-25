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
	if err := s.git.CheckRepository(ctx, target.Repository); err != nil {
		if errors.Is(err, entity.ErrGitNotFound) {
			err = entity.ErrRepositoryNotFound
		}
		return entity.FlowImportResponse{}, err
	}
	head, err := s.targetHead(ctx, target)
	if err != nil {
		return entity.FlowImportResponse{}, err
	}
	for attempt := 0; attempt < 3; attempt++ {
		result, nextHead, err := s.importAtHead(ctx, target, original, head)
		if nextHead == "" {
			return result, err
		}
		head = nextHead
	}
	return entity.FlowImportResponse{}, entity.ErrGitProvider
}

// importAtHead returns a new head for retry when an import must be resolved against a newer snapshot.
func (s Flows) importAtHead(ctx context.Context, target entity.FlowImportResponse, original []byte, head string) (entity.FlowImportResponse, string, error) {
	flow, err := entity.DecodeFlow(original)
	if err != nil {
		return entity.FlowImportResponse{}, "", err
	}
	if err := s.resolveChildren(ctx, target, head, flow); err != nil {
		return entity.FlowImportResponse{}, "", snapshotReadError(err)
	}

	previous, err := s.git.ReadFile(ctx, target.Repository, head, target.Path)
	var current *entity.GitFile
	switch {
	case err == nil:
		if flowMatches(previous.Content, flow, target.Path) {
			version, err := s.git.FileVersion(ctx, target.Repository, head, target.Path, previous)
			if err != nil {
				return entity.FlowImportResponse{}, "", snapshotReadError(err)
			}
			if err := s.confirmBranchContains(ctx, target, head); err != nil {
				return entity.FlowImportResponse{}, "", err
			}
			target.CommitSHA = version
			return target, "", nil
		}
		current = &previous
	case !errors.Is(err, entity.ErrGitNotFound):
		return entity.FlowImportResponse{}, "", snapshotReadError(err)
	}

	message := prepareFlowForWrite(flow, target.Path)
	data, err := encodeFlow(flow)
	if err != nil {
		return entity.FlowImportResponse{}, "", err
	}
	latest, err := s.snapshotHead(ctx, target)
	if err != nil {
		return entity.FlowImportResponse{}, "", err
	}
	if latest != head {
		if err := s.requireAncestor(ctx, target.Repository, head, latest); err != nil {
			return entity.FlowImportResponse{}, "", err
		}
		return entity.FlowImportResponse{}, latest, nil
	}

	commit, err := s.git.WriteFile(ctx, target.Repository, target.BranchName, target.Path, message, data, current)
	if err == nil && entity.ValidGitSHA(commit.SHA) && commit.SHA != head {
		if commit.ParentSHA != head {
			if err := s.requireAncestor(ctx, target.Repository, head, commit.SHA); err != nil {
				return entity.FlowImportResponse{}, "", err
			}
		}
		if err := s.confirmBranchContains(ctx, target, commit.SHA); err != nil {
			return entity.FlowImportResponse{}, "", err
		}
		target.CommitSHA = commit.SHA
		target.CommitCreated = true
		return target, "", nil
	}
	if err == nil {
		err = entity.ErrGitProvider
	}
	if terminalGitError(err) {
		return entity.FlowImportResponse{}, "", err
	}
	return s.confirmWrite(ctx, target, head, flow, err)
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

// confirmWrite checks whether a failed write already produced the desired snapshot or can be retried.
func (s Flows) confirmWrite(ctx context.Context, target entity.FlowImportResponse, previousHead string, flow map[string]any, failure error) (entity.FlowImportResponse, string, error) {
	head, err := s.snapshotHead(ctx, target)
	if err != nil {
		if errors.Is(err, entity.ErrTargetBranchChanged) || terminalGitError(err) {
			return entity.FlowImportResponse{}, "", err
		}
		if rejectedWrite(failure) || errors.Is(failure, entity.ErrGitNotFound) {
			return entity.FlowImportResponse{}, "", err
		}
		return entity.FlowImportResponse{}, "", failure
	}
	if head == previousHead {
		return entity.FlowImportResponse{}, "", failure
	}
	if err := s.requireAncestor(ctx, target.Repository, previousHead, head); err != nil {
		return entity.FlowImportResponse{}, "", err
	}

	file, err := s.git.ReadFile(ctx, target.Repository, head, target.Path)
	if err == nil && flowMatches(file.Content, flow, target.Path) {
		version, err := s.git.FileVersion(ctx, target.Repository, head, target.Path, file)
		if err != nil {
			return entity.FlowImportResponse{}, "", snapshotReadError(err)
		}
		if err := s.confirmBranchContains(ctx, target, head); err != nil {
			return entity.FlowImportResponse{}, "", err
		}
		target.CommitSHA = version
		return target, "", nil
	}
	if terminalGitError(err) || errors.Is(err, entity.ErrGitReferenceNotFound) {
		return entity.FlowImportResponse{}, "", snapshotReadError(err)
	}
	if rejectedWrite(failure) {
		if errors.Is(err, entity.ErrTargetPathConflict) {
			return entity.FlowImportResponse{}, "", err
		}
		if err == nil || errors.Is(err, entity.ErrGitNotFound) {
			return entity.FlowImportResponse{}, head, nil
		}
	}
	return entity.FlowImportResponse{}, "", failure
}

func (s Flows) snapshotHead(ctx context.Context, target entity.FlowImportResponse) (string, error) {
	head, err := s.targetHead(ctx, target)
	if errors.Is(err, entity.ErrTargetBranchNotFound) {
		return "", entity.ErrTargetBranchChanged
	}
	return head, err
}

func (s Flows) confirmBranchContains(ctx context.Context, target entity.FlowImportResponse, commit string) error {
	head, err := s.snapshotHead(ctx, target)
	if err != nil {
		return err
	}
	return s.requireAncestor(ctx, target.Repository, commit, head)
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
