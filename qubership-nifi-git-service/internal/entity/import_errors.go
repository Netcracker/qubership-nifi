package entity

import (
	"errors"
	"net/http"
)

// DescribeImportError maps an import failure to its HTTP status, code, and message.
func DescribeImportError(err error) (int, BatchFlowError) {
	var archiveError *BatchArchiveError
	if errors.As(err, &archiveError) {
		status, detail := DescribeImportError(archiveError.Cause)
		detail.Message = archiveError.Message
		return status, detail
	}
	var authError *GitAuthenticationError
	var permissionError *GitPermissionError
	switch {
	case errors.As(err, &authError):
		return http.StatusBadGateway, BatchFlowError{"PROVIDER_AUTHENTICATION_FAILED", "The Git provider rejected the credentials while " + authError.Operation + ". Ask the service operator to check GIT_TOKEN."}
	case errors.Is(err, ErrInvalidFlowRequest), errors.Is(err, ErrInvalidCoordinates):
		return http.StatusBadRequest, BatchFlowError{"INVALID_REQUEST", "The flow import parameters or child coordinates contain a missing or invalid field."}
	case errors.Is(err, ErrInvalidFlowFile):
		return http.StatusBadRequest, BatchFlowError{"INVALID_FLOW_FILE", "The request body must contain a valid JSON object."}
	case errors.Is(err, ErrInvalidArchive):
		return http.StatusBadRequest, BatchFlowError{"INVALID_ARCHIVE", "The ZIP archive is invalid."}
	case errors.Is(err, ErrArchiveLimitExceeded):
		return http.StatusRequestEntityTooLarge, BatchFlowError{"ARCHIVE_LIMIT_EXCEEDED", "The uploaded ZIP exceeds the configured archive size limit."}
	case errors.Is(err, ErrInvalidFlowDependencies):
		return http.StatusUnprocessableEntity, BatchFlowError{"INVALID_FLOW_DEPENDENCIES", "The archive contains a cyclic flow dependency."}
	case errors.Is(err, ErrRepositoryNotFound):
		return http.StatusNotFound, BatchFlowError{"REPOSITORY_NOT_FOUND", "The target repository could not be found."}
	case errors.Is(err, ErrTargetBranchNotFound):
		return http.StatusNotFound, BatchFlowError{"TARGET_BRANCH_NOT_FOUND", "The target namespace branch could not be found."}
	case errors.As(err, &permissionError):
		return http.StatusForbidden, BatchFlowError{"IMPORT_FORBIDDEN", "The configured Git credentials or repository rules forbid this import."}
	case errors.Is(err, ErrTargetBranchChanged):
		return http.StatusConflict, BatchFlowError{"TARGET_BRANCH_CHANGED", "The verified Git snapshot or confirmed import commit is no longer reachable from the target branch. Retry the import."}
	case errors.Is(err, ErrTargetPathConflict):
		return http.StatusConflict, BatchFlowError{"TARGET_PATH_CONFLICT", "The destination or an ancestor conflicts with an existing Git entry."}
	case errors.Is(err, ErrChildFlowNotFound):
		return http.StatusUnprocessableEntity, BatchFlowError{"CHILD_FLOW_NOT_FOUND", "Could not find the referenced child flow on the target branch. Check that the child was imported into this namespace."}
	case errors.Is(err, ErrChildFlowVersionNotFound):
		return http.StatusUnprocessableEntity, BatchFlowError{"CHILD_FLOW_VERSION_NOT_FOUND", "Could not find a commit for the referenced child flow on the target branch."}
	case errors.Is(err, ErrDependencyNotImported):
		return http.StatusUnprocessableEntity, BatchFlowError{"DEPENDENCY_NOT_IMPORTED", "A required child flow was not imported."}
	case errors.Is(err, ErrGitRateLimited):
		return http.StatusBadGateway, BatchFlowError{"PROVIDER_ERROR", "The Git provider rate limit was exceeded. Retry after the limit resets."}
	default:
		return http.StatusBadGateway, BatchFlowError{"PROVIDER_ERROR", "The Git provider did not confirm the result."}
	}
}
