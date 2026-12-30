package service

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
)

// ImportBatch validates the ZIP and its uncompressed flow sizes before importing flows in dependency order.
// Request validation and target lookup errors are returned directly. Once processing starts,
// it returns an outcome for every flow in the archive.
func (s Flows) ImportBatch(ctx context.Context, request entity.BatchImportRequest, archiveRoot string, maxArchiveSize, maxFlowSize int) (entity.BatchImportResponse, error) {
	if !entity.ValidNamespace(request.Namespace) {
		return entity.BatchImportResponse{}, entity.ErrInvalidFlowRequest
	}
	flows, err := readBatchArchive(ctx, request.Archive, archiveRoot, maxArchiveSize, maxFlowSize)
	if err != nil {
		return entity.BatchImportResponse{}, err
	}
	ordered, err := orderBatchFlows(ctx, flows)
	if err != nil {
		return entity.BatchImportResponse{}, err
	}
	target := entity.FlowImportResponse{
		Provider: s.providerName, Repository: s.repository, BranchName: "nifi-" + request.Namespace,
	}
	head, err := s.checkImportTarget(ctx, target)
	if err != nil {
		return entity.BatchImportResponse{}, err
	}
	verifiedHead := head

	versions := make(map[string]string, len(ordered))
	for _, flow := range ordered {
		versions[flow.path] = ""
	}
	response := entity.BatchImportResponse{
		Provider: target.Provider, Repository: target.Repository, BranchName: target.BranchName,
		Results: make([]entity.BatchFlowResult, 0, len(ordered)),
	}
	var stopError error
	for i, flow := range ordered {
		if stopError == nil {
			stopError = ctx.Err()
		}
		if stopError != nil {
			response.Results = append(response.Results, batchFailureResult(flow.path, entity.BatchFlowStatusSkipped, stopError))
			continue
		}
		if childPath := unimportedBatchChild(flow, versions); childPath != "" {
			response.Results = append(response.Results, entity.BatchFlowResult{
				Path: flow.path, Status: entity.BatchFlowStatusSkipped,
				Error: &entity.BatchFlowError{
					Code: "DEPENDENCY_NOT_IMPORTED", Message: "Required child flow " + childPath + " was not imported.",
				},
			})
			continue
		}
		target.Path = flow.path
		if i > 0 {
			head, err = s.snapshotHead(ctx, target)
			if err != nil {
				stopError = err
				response.Results = append(response.Results, batchFailureResult(flow.path, entity.BatchFlowStatusSkipped, stopError))
				continue
			}
			if err := s.requireAncestor(ctx, target.Repository, verifiedHead, head); err != nil {
				stopError = snapshotReadError(err)
				response.Results = append(response.Results, batchFailureResult(flow.path, entity.BatchFlowStatusSkipped, stopError))
				continue
			}
			verifiedHead = head
		}
		original, err := readArchiveEntry(ctx, flow.entry, maxFlowSize)
		if err != nil {
			status := entity.BatchFlowStatusFailed
			if ctx.Err() != nil {
				stopError = ctx.Err()
				status = entity.BatchFlowStatusSkipped
				err = stopError
			}
			response.Results = append(response.Results, batchFailureResult(flow.path, status, err))
			continue
		}
		result, err := s.importFlow(ctx, target, original, head, versions)
		verifiedHead = result.verifiedHead
		if err != nil {
			response.Results = append(response.Results, batchFailureResult(flow.path, batchFailureStatus(err), err))
			stopError = batchStopReason(ctx, result, err)
			continue
		}
		versions[flow.path] = result.response.CommitSHA
		status := entity.BatchFlowStatusUnchanged
		if result.response.CommitCreated {
			status = entity.BatchFlowStatusCommitted
		}
		response.Results = append(response.Results, entity.BatchFlowResult{
			Path: flow.path, Status: status, CommitSHA: result.response.CommitSHA,
		})
	}
	finishBatchResponse(&response, stopError)
	return response, nil
}

func unimportedBatchChild(flow batchFlow, versions map[string]string) string {
	for _, path := range flow.childPaths {
		if sha, inBatch := versions[path]; inBatch && sha == "" {
			return path
		}
	}
	return ""
}

func batchFailureStatus(err error) entity.BatchFlowStatus {
	var unknown *entity.UnconfirmedFlowWriteError
	switch {
	case errors.As(err, &unknown):
		return entity.BatchFlowStatusUnknown
	case errors.Is(err, entity.ErrDependencyNotImported), errors.Is(err, entity.ErrChildFlowNotFound),
		errors.Is(err, entity.ErrChildFlowVersionNotFound):
		return entity.BatchFlowStatusSkipped
	default:
		return entity.BatchFlowStatusFailed
	}
}

func batchFailureResult(path string, status entity.BatchFlowStatus, err error) entity.BatchFlowResult {
	_, detail := entity.DescribeImportError(err)
	var childError *entity.ChildReferenceError
	if errors.As(err, &childError) {
		detail.ChildReference = childError.Reference
	}
	switch {
	case errors.Is(err, context.Canceled):
		detail.Message = "The import operation was canceled."
	case errors.Is(err, context.DeadlineExceeded):
		detail.Message = "The import operation timed out."
	}
	return entity.BatchFlowResult{Path: path, Status: status, Error: &detail}
}

func batchStopReason(ctx context.Context, result flowImportResult, err error) error {
	if result.stopError != nil {
		return snapshotReadError(result.stopError)
	}
	var authError *entity.GitAuthenticationError
	var permissionError *entity.GitPermissionError
	switch {
	case errors.As(err, &authError), errors.Is(err, entity.ErrGitRateLimited), errors.Is(err, entity.ErrTargetBranchChanged),
		errors.Is(err, entity.ErrRepositoryNotFound), errors.Is(err, entity.ErrTargetBranchNotFound):
		return err
	case errors.As(err, &permissionError) && (!permissionError.Write || permissionError.Global):
		return err
	default:
		return ctx.Err()
	}
}

func finishBatchResponse(response *entity.BatchImportResponse, stopError error) {
	slices.SortFunc(response.Results, func(a, b entity.BatchFlowResult) int { return strings.Compare(a.Path, b.Path) })
	var successful int
	var unknown bool
	for _, result := range response.Results {
		switch result.Status {
		case entity.BatchFlowStatusCommitted, entity.BatchFlowStatusUnchanged:
			successful++
		case entity.BatchFlowStatusUnknown:
			unknown = true
		}
	}
	switch {
	case unknown:
		response.Status = entity.BatchStatusUnknown
		response.Code = "PROVIDER_ERROR"
		response.Message = "One or more Git writes could not be confirmed."
		return
	case successful == len(response.Results):
		response.Status = entity.BatchStatusSucceeded
	case successful > 0:
		response.Status = entity.BatchStatusPartiallySucceeded
	default:
		response.Status = entity.BatchStatusFailed
		response.Code = "BATCH_IMPORT_FAILED"
		response.Message = "No flow was successfully imported."
	}
	if errors.Is(stopError, entity.ErrTargetBranchChanged) {
		_, detail := entity.DescribeImportError(stopError)
		response.Code = detail.Code
		response.Message = detail.Message
	}
}
