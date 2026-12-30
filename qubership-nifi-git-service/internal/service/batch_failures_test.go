package service

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
)

const (
	batchApplicationPath = "nifi/versioned-flows/application/main.json"
	batchBillingPath     = "nifi/versioned-flows/billing/payments.json"
	batchDependencyError = "DEPENDENCY_NOT_IMPORTED"
	batchPathConflict    = "The destination or an ancestor conflicts with an existing Git entry."
	batchRateLimit       = "The Git provider rate limit was exceeded. Retry after the limit resets."
	batchBranchChanged   = "The verified Git snapshot or confirmed import commit is no longer reachable from the target branch. Retry the import."
	batchProviderFailure = "The Git provider did not confirm the result."
	batchForbidden       = "The configured Git credentials or repository rules forbid this import."
)

func TestImportBatchContinuesIndependentFlowsAndRetriesPartialImport(t *testing.T) {
	archive := dependencyFailureArchive(t, true)
	git := newSharedImportGit(t, []sharedImportStep{
		{call: "check repository"}, {call: "branch " + sharedBranch, sha: initialHead},
		{call: "read " + initialHead + " " + sharedChildPath, err: entity.ErrTargetPathConflict},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "read " + initialHead + " " + batchBillingPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "write " + sharedBranch + " " + batchBillingPath, commit: entity.GitCommit{SHA: externalSHA, ParentSHA: initialHead}},
		{call: "branch " + sharedBranch, sha: externalSHA},
	})
	got, err := runTestBatch(t, git, archive)
	want := batchTestResponse(entity.BatchStatusPartiallySucceeded, "", "", []entity.BatchFlowResult{
		batchTestFailure(batchApplicationPath, entity.BatchFlowStatusSkipped, batchDependencyError, "Required child flow "+sharedParentPath+" was not imported."),
		{Path: batchBillingPath, Status: entity.BatchFlowStatusCommitted, CommitSHA: externalSHA},
		batchTestFailure(sharedParentPath, entity.BatchFlowStatusSkipped, batchDependencyError, "Required child flow "+sharedChildPath+" was not imported."),
		batchTestFailure(sharedChildPath, entity.BatchFlowStatusFailed, "TARGET_PATH_CONFLICT", batchPathConflict),
	})
	assertBatchResponse(t, got, err, want)
	if len(git.writes) != 1 || git.writes[0].path != batchBillingPath {
		t.Fatalf("Git writes = %+v, want one independent flow write", git.writes)
	}
	billingContent := git.writes[0].content

	retryGit := newSharedImportGit(t, []sharedImportStep{
		{call: "check repository"}, {call: "branch " + sharedBranch, sha: externalSHA},
		{call: "read " + externalSHA + " " + sharedChildPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: externalSHA},
		{call: "write " + sharedBranch + " " + sharedChildPath, commit: entity.GitCommit{SHA: childSHA, ParentSHA: externalSHA}},
		{call: "branch " + sharedBranch, sha: childSHA},
		{call: "branch " + sharedBranch, sha: childSHA},
		{call: "read " + childSHA + " " + sharedParentPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: childSHA},
		{call: "write " + sharedBranch + " " + sharedParentPath, commit: entity.GitCommit{SHA: parentSHA, ParentSHA: childSHA}},
		{call: "branch " + sharedBranch, sha: parentSHA},
		{call: "branch " + sharedBranch, sha: parentSHA},
		{call: "read " + parentSHA + " " + batchApplicationPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: parentSHA},
		{call: "write " + sharedBranch + " " + batchApplicationPath, commit: entity.GitCommit{SHA: advancedHead, ParentSHA: parentSHA}},
		{call: "branch " + sharedBranch, sha: advancedHead},
		{call: "branch " + sharedBranch, sha: advancedHead},
		{call: "read " + advancedHead + " " + batchBillingPath, file: entity.GitFile{Content: billingContent}},
		{call: "version " + advancedHead + " " + batchBillingPath, sha: externalSHA},
		{call: "branch " + sharedBranch, sha: advancedHead},
	})
	got, err = runTestBatch(t, retryGit, archive)
	want = batchTestResponse(entity.BatchStatusSucceeded, "", "", []entity.BatchFlowResult{
		{Path: batchApplicationPath, Status: entity.BatchFlowStatusCommitted, CommitSHA: advancedHead},
		{Path: batchBillingPath, Status: entity.BatchFlowStatusUnchanged, CommitSHA: externalSHA},
		{Path: sharedParentPath, Status: entity.BatchFlowStatusCommitted, CommitSHA: parentSHA},
		{Path: sharedChildPath, Status: entity.BatchFlowStatusCommitted, CommitSHA: childSHA},
	})
	assertBatchResponse(t, got, err, want)
	if len(retryGit.writes) != 3 {
		t.Fatalf("Git writes on repeat = %d, want 3", len(retryGit.writes))
	}
	assertBatchChildReference(t, retryGit.writes[1], childSHA)
}

func TestImportBatchFailsWhenAllFlowsFailOrAreSkipped(t *testing.T) {
	archive := dependencyFailureArchive(t, false)
	git := newSharedImportGit(t, []sharedImportStep{
		{call: "check repository"}, {call: "branch " + sharedBranch, sha: initialHead},
		{call: "read " + initialHead + " " + sharedChildPath, err: entity.ErrTargetPathConflict},
	})
	got, err := runTestBatch(t, git, archive)
	want := batchTestResponse(entity.BatchStatusFailed, "BATCH_IMPORT_FAILED", "No flow was successfully imported.", []entity.BatchFlowResult{
		batchTestFailure(batchApplicationPath, entity.BatchFlowStatusSkipped, batchDependencyError, "Required child flow "+sharedParentPath+" was not imported."),
		batchTestFailure(sharedParentPath, entity.BatchFlowStatusSkipped, batchDependencyError, "Required child flow "+sharedChildPath+" was not imported."),
		batchTestFailure(sharedChildPath, entity.BatchFlowStatusFailed, "TARGET_PATH_CONFLICT", batchPathConflict),
	})
	assertBatchResponse(t, got, err, want)
}

func TestImportBatchSkipsFlowWithMissingExternalChild(t *testing.T) {
	archive := makeBatchZIP(t, batchZIPEntry{name: "orders/parent.json", content: `{"children":[
		{"versionedFlowCoordinates":{"bucketId":"external","flowId":"lookup"}},
		{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"customer","branch":"old","version":"old","storageLocation":"source"}}
	]}`})
	tests := []struct {
		name    string
		steps   []sharedImportStep
		code    string
		message string
	}{
		{
			name: "missing child file", steps: []sharedImportStep{{call: "metadata " + initialHead + " " + sharedChildPath, err: entity.ErrGitNotFound}},
			code: "CHILD_FLOW_NOT_FOUND", message: "Could not find the referenced child flow on the target branch. Check that the child was imported into this namespace.",
		},
		{
			name: "missing child version", steps: []sharedImportStep{
				{call: "metadata " + initialHead + " " + sharedChildPath},
				{call: "version " + initialHead + " " + sharedChildPath, err: entity.ErrGitNotFound},
			},
			code: "CHILD_FLOW_VERSION_NOT_FOUND", message: "Could not find a commit for the referenced child flow on the target branch.",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			steps := append([]sharedImportStep{
				{call: "check repository"}, {call: "branch " + sharedBranch, sha: initialHead},
				{call: "metadata " + initialHead + " " + externalPath},
				{call: "version " + initialHead + " " + externalPath, sha: externalSHA},
			}, tt.steps...)
			got, err := runTestBatch(t, newSharedImportGit(t, steps), archive)
			failure := batchTestFailure(sharedParentPath, entity.BatchFlowStatusSkipped, tt.code, tt.message)
			failure.Error.ChildReference = map[string]any{
				"bucketId": "shared", "flowId": "customer", "branch": "old", "version": "old", "storageLocation": "source",
			}
			want := batchTestResponse(entity.BatchStatusFailed, "BATCH_IMPORT_FAILED", "No flow was successfully imported.", []entity.BatchFlowResult{
				failure,
			})
			assertBatchResponse(t, got, err, want)
		})
	}
}

func TestImportBatchContinuesAfterUnconfirmedWrite(t *testing.T) {
	archive := dependencyFailureArchive(t, true)
	git := newSharedImportGit(t, []sharedImportStep{
		{call: "check repository"}, {call: "branch " + sharedBranch, sha: initialHead},
		{call: "read " + initialHead + " " + sharedChildPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "write " + sharedBranch + " " + sharedChildPath, err: context.DeadlineExceeded},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "read " + initialHead + " " + batchBillingPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "write " + sharedBranch + " " + batchBillingPath, commit: entity.GitCommit{SHA: externalSHA, ParentSHA: initialHead}},
		{call: "branch " + sharedBranch, sha: externalSHA},
	})
	got, err := runTestBatch(t, git, archive)
	want := batchTestResponse(entity.BatchStatusUnknown, "PROVIDER_ERROR", "One or more Git writes could not be confirmed.", []entity.BatchFlowResult{
		batchTestFailure(batchApplicationPath, entity.BatchFlowStatusSkipped, batchDependencyError, "Required child flow "+sharedParentPath+" was not imported."),
		{Path: batchBillingPath, Status: entity.BatchFlowStatusCommitted, CommitSHA: externalSHA},
		batchTestFailure(sharedParentPath, entity.BatchFlowStatusSkipped, batchDependencyError, "Required child flow "+sharedChildPath+" was not imported."),
		batchTestFailure(sharedChildPath, entity.BatchFlowStatusUnknown, "PROVIDER_ERROR", "The import operation timed out."),
	})
	assertBatchResponse(t, got, err, want)
}

func TestImportBatchUsesRecoveredChildVersionAfterAmbiguousWrite(t *testing.T) {
	archive := makeBatchZIP(t, batchZIPEntry{name: "orders/parent.json", content: parentWithChild}, batchZIPEntry{name: "shared/customer.json", content: `{}`})
	git := newSharedImportGit(t, []sharedImportStep{
		{call: "check repository"}, {call: "branch " + sharedBranch, sha: initialHead},
		{call: "read " + initialHead + " " + sharedChildPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "write " + sharedBranch + " " + sharedChildPath, err: entity.ErrGitProvider},
		{call: "branch " + sharedBranch, sha: advancedHead},
		{call: "ancestor " + initialHead + " " + advancedHead, reachable: true},
		{call: "read " + advancedHead + " " + sharedChildPath, file: entity.GitFile{Content: []byte(`{}`)}},
		{call: "version " + advancedHead + " " + sharedChildPath, sha: childSHA},
		{call: "branch " + sharedBranch, sha: advancedHead},
		{call: "branch " + sharedBranch, sha: advancedHead},
		{call: "ancestor " + childSHA + " " + advancedHead, reachable: true},
		{call: "read " + advancedHead + " " + sharedParentPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: advancedHead},
		{call: "write " + sharedBranch + " " + sharedParentPath, commit: entity.GitCommit{SHA: parentSHA, ParentSHA: advancedHead}},
		{call: "branch " + sharedBranch, sha: parentSHA},
	})
	got, err := runTestBatch(t, git, archive)
	want := batchTestResponse(entity.BatchStatusSucceeded, "", "", []entity.BatchFlowResult{
		{Path: sharedParentPath, Status: entity.BatchFlowStatusCommitted, CommitSHA: parentSHA},
		{Path: sharedChildPath, Status: entity.BatchFlowStatusUnchanged, CommitSHA: childSHA},
	})
	assertBatchResponse(t, got, err, want)
	if len(git.writes) != 2 {
		t.Fatalf("Git write attempts = %d, want one child and one parent attempt", len(git.writes))
	}
	assertBatchChildReference(t, git.writes[1], childSHA)
}

func TestImportBatchStopsAfterRateLimitWithConfirmedResults(t *testing.T) {
	archive := makeBatchZIP(t,
		batchZIPEntry{name: "billing/payments.json", content: `{}`},
		batchZIPEntry{name: "orders/parent.json", content: parentWithChild},
		batchZIPEntry{name: "shared/customer.json", content: `{}`},
	)
	git := newSharedImportGit(t, []sharedImportStep{
		{call: "check repository"}, {call: "branch " + sharedBranch, sha: initialHead},
		{call: "read " + initialHead + " " + batchBillingPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "write " + sharedBranch + " " + batchBillingPath, commit: entity.GitCommit{SHA: externalSHA, ParentSHA: initialHead}},
		{call: "branch " + sharedBranch, sha: externalSHA},
		{call: "branch " + sharedBranch, sha: externalSHA},
		{call: "read " + externalSHA + " " + sharedChildPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: externalSHA},
		{call: "write " + sharedBranch + " " + sharedChildPath, err: entity.ErrGitRateLimited},
	})
	got, err := runTestBatch(t, git, archive)
	want := batchTestResponse(entity.BatchStatusPartiallySucceeded, "", "", []entity.BatchFlowResult{
		{Path: batchBillingPath, Status: entity.BatchFlowStatusCommitted, CommitSHA: externalSHA},
		batchTestFailure(sharedParentPath, entity.BatchFlowStatusSkipped, "PROVIDER_ERROR", batchRateLimit),
		batchTestFailure(sharedChildPath, entity.BatchFlowStatusFailed, "PROVIDER_ERROR", batchRateLimit),
	})
	assertBatchResponse(t, got, err, want)
}

func TestImportBatchStopsOnUnconfirmedWriteWithGlobalError(t *testing.T) {
	archive := dependencyFailureArchive(t, true)
	tests := []struct {
		name    string
		steps   []sharedImportStep
		code    string
		message string
	}{
		{
			name:  "rate limit prevents confirmation",
			steps: []sharedImportStep{{call: "branch " + sharedBranch, err: entity.ErrGitRateLimited}},
			code:  "PROVIDER_ERROR", message: batchRateLimit,
		},
		{
			name: "branch rewritten before confirmation",
			steps: []sharedImportStep{
				{call: "branch " + sharedBranch, sha: advancedHead},
				{call: "ancestor " + initialHead + " " + advancedHead, reachable: false},
			},
			code: "TARGET_BRANCH_CHANGED", message: batchBranchChanged,
		},
		{
			name:  "branch cannot be checked",
			steps: []sharedImportStep{{call: "branch " + sharedBranch, err: entity.ErrGitProvider}},
			code:  "PROVIDER_ERROR", message: batchProviderFailure,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			steps := append([]sharedImportStep{
				{call: "check repository"}, {call: "branch " + sharedBranch, sha: initialHead},
				{call: "read " + initialHead + " " + sharedChildPath, err: entity.ErrGitNotFound},
				{call: "branch " + sharedBranch, sha: initialHead},
				{call: "write " + sharedBranch + " " + sharedChildPath, err: entity.ErrGitProvider},
			}, tt.steps...)
			got, err := runTestBatch(t, newSharedImportGit(t, steps), archive)
			want := batchTestResponse(entity.BatchStatusUnknown, "PROVIDER_ERROR", "One or more Git writes could not be confirmed.", []entity.BatchFlowResult{
				batchTestFailure(batchApplicationPath, entity.BatchFlowStatusSkipped, tt.code, tt.message),
				batchTestFailure(batchBillingPath, entity.BatchFlowStatusSkipped, tt.code, tt.message),
				batchTestFailure(sharedParentPath, entity.BatchFlowStatusSkipped, tt.code, tt.message),
				batchTestFailure(sharedChildPath, entity.BatchFlowStatusUnknown, tt.code, tt.message),
			})
			assertBatchResponse(t, got, err, want)
		})
	}
}

func TestImportBatchStopsOnGlobalReadOrPermissionFailure(t *testing.T) {
	archive := makeBatchZIP(t, batchZIPEntry{name: "billing/payments.json", content: `{}`}, batchZIPEntry{name: "orders/parent.json", content: `{}`})
	tests := []struct {
		name    string
		steps   []sharedImportStep
		code    string
		message string
	}{
		{
			name: "authentication failed", steps: []sharedImportStep{{call: "read " + initialHead + " " + batchBillingPath, err: &entity.GitAuthenticationError{Operation: "reading the flow"}}},
			code: "PROVIDER_AUTHENTICATION_FAILED", message: "The Git provider rejected the credentials while reading the flow. Ask the service operator to check GIT_TOKEN.",
		},
		{
			name: "read permission denied", steps: []sharedImportStep{{call: "read " + initialHead + " " + batchBillingPath, err: &entity.GitPermissionError{Operation: "reading the flow"}}},
			code: "IMPORT_FORBIDDEN", message: batchForbidden,
		},
		{
			name: "target branch unavailable before write", steps: []sharedImportStep{
				{call: "read " + initialHead + " " + batchBillingPath, err: entity.ErrGitNotFound},
				{call: "branch " + sharedBranch, err: entity.ErrGitProvider},
			},
			code: "PROVIDER_ERROR", message: batchProviderFailure,
		},
		{
			name: "branch-wide write denied", steps: []sharedImportStep{
				{call: "read " + initialHead + " " + batchBillingPath, err: entity.ErrGitNotFound},
				{call: "branch " + sharedBranch, sha: initialHead},
				{call: "write " + sharedBranch + " " + batchBillingPath, err: &entity.GitPermissionError{Operation: "writing the flow", Write: true, Global: true}},
			},
			code: "IMPORT_FORBIDDEN", message: batchForbidden,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			steps := append([]sharedImportStep{{call: "check repository"}, {call: "branch " + sharedBranch, sha: initialHead}}, tt.steps...)
			got, err := runTestBatch(t, newSharedImportGit(t, steps), archive)
			want := batchTestResponse(entity.BatchStatusFailed, "BATCH_IMPORT_FAILED", "No flow was successfully imported.", []entity.BatchFlowResult{
				batchTestFailure(batchBillingPath, entity.BatchFlowStatusFailed, tt.code, tt.message),
				batchTestFailure(sharedParentPath, entity.BatchFlowStatusSkipped, tt.code, tt.message),
			})
			assertBatchResponse(t, got, err, want)
		})
	}
}

func TestImportBatchContinuesAfterFlowSpecificWriteDenial(t *testing.T) {
	archive := makeBatchZIP(t, batchZIPEntry{name: "billing/payments.json", content: `{}`}, batchZIPEntry{name: "orders/parent.json", content: `{}`})
	git := newSharedImportGit(t, []sharedImportStep{
		{call: "check repository"}, {call: "branch " + sharedBranch, sha: initialHead},
		{call: "read " + initialHead + " " + batchBillingPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "write " + sharedBranch + " " + batchBillingPath, err: &entity.GitPermissionError{Operation: "writing the flow", Write: true}},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "read " + initialHead + " " + sharedParentPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "write " + sharedBranch + " " + sharedParentPath, commit: entity.GitCommit{SHA: parentSHA, ParentSHA: initialHead}},
		{call: "branch " + sharedBranch, sha: parentSHA},
	})
	got, err := runTestBatch(t, git, archive)
	want := batchTestResponse(entity.BatchStatusPartiallySucceeded, "", "", []entity.BatchFlowResult{
		batchTestFailure(batchBillingPath, entity.BatchFlowStatusFailed, "IMPORT_FORBIDDEN", batchForbidden),
		{Path: sharedParentPath, Status: entity.BatchFlowStatusCommitted, CommitSHA: parentSHA},
	})
	assertBatchResponse(t, got, err, want)
}

func TestImportBatchStopsWhenContextCanceledDuringWrite(t *testing.T) {
	archive := makeBatchZIP(t, batchZIPEntry{name: "billing/payments.json", content: `{}`}, batchZIPEntry{name: "orders/parent.json", content: `{}`})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	git := newSharedImportGit(t, []sharedImportStep{
		{call: "check repository"}, {call: "branch " + sharedBranch, sha: initialHead},
		{call: "read " + initialHead + " " + batchBillingPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "write " + sharedBranch + " " + batchBillingPath, err: context.Canceled, after: cancel},
	})
	got, err := NewFlows("gitlab", sharedRepository, git).ImportBatch(ctx, entity.BatchImportRequest{Namespace: "dev", Archive: archive}, "/", len(archive), entity.DefaultBatchFlowSize)
	want := batchTestResponse(entity.BatchStatusUnknown, "PROVIDER_ERROR", "One or more Git writes could not be confirmed.", []entity.BatchFlowResult{
		batchTestFailure(batchBillingPath, entity.BatchFlowStatusUnknown, "PROVIDER_ERROR", "The import operation was canceled."),
		batchTestFailure(sharedParentPath, entity.BatchFlowStatusSkipped, "PROVIDER_ERROR", "The import operation was canceled."),
	})
	assertBatchResponse(t, got, err, want)
}

func TestImportBatchReportsKnownBranchDeletionAfterAcknowledgedWrite(t *testing.T) {
	archive := makeBatchZIP(t, batchZIPEntry{name: "billing/payments.json", content: `{}`}, batchZIPEntry{name: "orders/parent.json", content: `{}`})
	git := newSharedImportGit(t, []sharedImportStep{
		{call: "check repository"}, {call: "branch " + sharedBranch, sha: initialHead},
		{call: "read " + initialHead + " " + batchBillingPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "write " + sharedBranch + " " + batchBillingPath, commit: entity.GitCommit{SHA: childSHA, ParentSHA: initialHead}},
		{call: "branch " + sharedBranch, err: entity.ErrGitNotFound},
	})
	got, err := runTestBatch(t, git, archive)
	want := batchTestResponse(entity.BatchStatusFailed, "TARGET_BRANCH_CHANGED", batchBranchChanged, []entity.BatchFlowResult{
		batchTestFailure(batchBillingPath, entity.BatchFlowStatusFailed, "TARGET_BRANCH_CHANGED", batchBranchChanged),
		batchTestFailure(sharedParentPath, entity.BatchFlowStatusSkipped, "TARGET_BRANCH_CHANGED", batchBranchChanged),
	})
	assertBatchResponse(t, got, err, want)
}

func TestImportBatchReturnsTargetLookupErrorBeforeProcessing(t *testing.T) {
	archive := makeBatchZIP(t, batchZIPEntry{name: "orders/parent.json", content: `{}`})
	tests := []struct {
		name  string
		steps []sharedImportStep
		cause error
	}{
		{"missing repository", []sharedImportStep{{call: "check repository", err: entity.ErrGitNotFound}}, entity.ErrRepositoryNotFound},
		{"missing branch", []sharedImportStep{{call: "check repository"}, {call: "branch " + sharedBranch, err: entity.ErrGitNotFound}}, entity.ErrTargetBranchNotFound},
		{"rate limit at repository check", []sharedImportStep{{call: "check repository", err: entity.ErrGitRateLimited}}, entity.ErrGitRateLimited},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := runTestBatch(t, newSharedImportGit(t, tt.steps), archive)
			if !errors.Is(err, tt.cause) || !reflect.DeepEqual(got, entity.BatchImportResponse{}) {
				t.Errorf("ImportBatch() = %s, %v; want empty response and %v", batchResponseJSON(t, got), err, tt.cause)
			}
		})
	}
}

func dependencyFailureArchive(t *testing.T, independent bool) []byte {
	t.Helper()
	entries := []batchZIPEntry{
		{name: "application/main.json", content: `{"versionedFlowCoordinates":{"bucketId":"orders","flowId":"parent"}}`},
		{name: "orders/parent.json", content: parentWithChild},
		{name: "shared/customer.json", content: `{}`},
	}
	if independent {
		entries = append(entries, batchZIPEntry{name: "billing/payments.json", content: `{}`})
	}
	return makeBatchZIP(t, entries...)
}

func runTestBatch(t *testing.T, git *sharedImportGit, archive []byte) (entity.BatchImportResponse, error) {
	return NewFlows("gitlab", sharedRepository, git).ImportBatch(t.Context(), entity.BatchImportRequest{Namespace: "dev", Archive: archive}, "/", len(archive), entity.DefaultBatchFlowSize)
}

func batchTestResponse(status entity.BatchStatus, code, message string, results []entity.BatchFlowResult) entity.BatchImportResponse {
	return entity.BatchImportResponse{Provider: "gitlab", Repository: sharedRepository, BranchName: sharedBranch, Status: status, Code: code, Message: message, Results: results}
}

func batchTestFailure(path string, status entity.BatchFlowStatus, code, message string) entity.BatchFlowResult {
	return entity.BatchFlowResult{Path: path, Status: status, Error: &entity.BatchFlowError{Code: code, Message: message}}
}

func assertBatchResponse(t *testing.T, got entity.BatchImportResponse, err error, want entity.BatchImportResponse) {
	t.Helper()
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("ImportBatch() = %s, %v; want %s, nil", batchResponseJSON(t, got), err, batchResponseJSON(t, want))
	}
}

func batchResponseJSON(t *testing.T, response entity.BatchImportResponse) string {
	t.Helper()
	data, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshal batch response: %v", err)
	}
	return string(data)
}
