package service

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
)

func TestImportBatchCreatesUpdatesAndReusesFlowVersions(t *testing.T) {
	const (
		root        = "nifi/versioned-flows"
		billingPath = "nifi/versioned-flows/billing/parent.json"
		billingSHA  = advancedHead
	)
	archive := makeBatchZIP(t,
		batchZIPEntry{name: root + "/orders/parent.json", content: parentWithChild},
		batchZIPEntry{name: root + "/billing/parent.json", content: parentWithChild},
		batchZIPEntry{name: root + "/shared/customer.json", content: `{"flowContents":{}}`},
	)
	request := entity.BatchImportRequest{Namespace: "dev", Archive: archive}
	previousBilling := entity.GitFile{Content: []byte(`{"old":true}`), BlobSHA: initialHead, LastCommitSHA: initialHead}
	git := newSharedImportGit(t, []sharedImportStep{
		{call: "check repository"},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "read " + initialHead + " " + sharedChildPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "write " + sharedBranch + " " + sharedChildPath, commit: entity.GitCommit{SHA: childSHA, ParentSHA: initialHead}},
		{call: "branch " + sharedBranch, sha: childSHA},
		{call: "branch " + sharedBranch, sha: childSHA},
		{call: "read " + childSHA + " " + billingPath, file: previousBilling},
		{call: "branch " + sharedBranch, sha: childSHA},
		{call: "write " + sharedBranch + " " + billingPath, commit: entity.GitCommit{SHA: billingSHA, ParentSHA: childSHA}},
		{call: "branch " + sharedBranch, sha: billingSHA},
		{call: "branch " + sharedBranch, sha: billingSHA},
		{call: "ancestor " + childSHA + " " + billingSHA, reachable: true},
		{call: "read " + billingSHA + " " + sharedParentPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: billingSHA},
		{call: "write " + sharedBranch + " " + sharedParentPath, commit: entity.GitCommit{SHA: parentSHA, ParentSHA: billingSHA}},
		{call: "branch " + sharedBranch, sha: parentSHA},
	})
	service := NewFlows("gitlab", sharedRepository, git)
	got, err := service.ImportBatch(t.Context(), request, root, len(archive), entity.DefaultBatchFlowSize)
	want := entity.BatchImportResponse{
		Provider: "gitlab", Repository: sharedRepository, BranchName: sharedBranch, Status: entity.BatchStatusSucceeded,
		Results: []entity.BatchFlowResult{
			{Path: billingPath, Status: entity.BatchFlowStatusCommitted, CommitSHA: billingSHA},
			{Path: sharedParentPath, Status: entity.BatchFlowStatusCommitted, CommitSHA: parentSHA},
			{Path: sharedChildPath, Status: entity.BatchFlowStatusCommitted, CommitSHA: childSHA},
		},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ImportBatch() = %s, %v; want %s, nil", batchResponseJSON(t, got), err, batchResponseJSON(t, want))
	}
	if len(git.writes) != 3 {
		t.Fatalf("Git writes = %d, want 3", len(git.writes))
	}
	childWrite, billingWrite, parentWrite := git.writes[0], git.writes[1], git.writes[2]
	if childWrite.path != sharedChildPath || billingWrite.path != billingPath || parentWrite.path != sharedParentPath {
		t.Errorf("write paths = %q, %q, %q; want child, billing, and orders in dependency order", childWrite.path, billingWrite.path, parentWrite.path)
	}
	if childWrite.previous != nil || parentWrite.previous != nil || !reflect.DeepEqual(billingWrite.previous, &previousBilling) {
		t.Errorf("previous files = %+v, %+v, %+v; want create child, update billing, create orders", childWrite.previous, billingWrite.previous, parentWrite.previous)
	}
	assertBatchChildReference(t, billingWrite, childSHA)
	assertBatchChildReference(t, parentWrite, childSHA)

	retryGit := newSharedImportGit(t, []sharedImportStep{
		{call: "check repository"},
		{call: "branch " + sharedBranch, sha: parentSHA},
		{call: "read " + parentSHA + " " + sharedChildPath, file: entity.GitFile{Content: childWrite.content}},
		{call: "version " + parentSHA + " " + sharedChildPath, sha: childSHA},
		{call: "branch " + sharedBranch, sha: parentSHA},
		{call: "branch " + sharedBranch, sha: parentSHA},
		{call: "ancestor " + childSHA + " " + parentSHA, reachable: true},
		{call: "read " + parentSHA + " " + billingPath, file: entity.GitFile{Content: billingWrite.content}},
		{call: "version " + parentSHA + " " + billingPath, sha: billingSHA},
		{call: "branch " + sharedBranch, sha: parentSHA},
		{call: "branch " + sharedBranch, sha: parentSHA},
		{call: "ancestor " + childSHA + " " + parentSHA, reachable: true},
		{call: "read " + parentSHA + " " + sharedParentPath, file: entity.GitFile{Content: parentWrite.content}},
		{call: "version " + parentSHA + " " + sharedParentPath, sha: parentSHA},
		{call: "branch " + sharedBranch, sha: parentSHA},
	})
	got, err = NewFlows("gitlab", sharedRepository, retryGit).ImportBatch(t.Context(), request, root, len(archive), entity.DefaultBatchFlowSize)
	want.Results = []entity.BatchFlowResult{
		{Path: billingPath, Status: entity.BatchFlowStatusUnchanged, CommitSHA: billingSHA},
		{Path: sharedParentPath, Status: entity.BatchFlowStatusUnchanged, CommitSHA: parentSHA},
		{Path: sharedChildPath, Status: entity.BatchFlowStatusUnchanged, CommitSHA: childSHA},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("repeated ImportBatch() = %s, %v; want %s, nil", batchResponseJSON(t, got), err, batchResponseJSON(t, want))
	}
	if len(retryGit.writes) != 0 {
		t.Errorf("Git writes after repeated import = %d, want 0", len(retryGit.writes))
	}
}

func TestImportBatchUsesUnchangedChildVersionForNewParent(t *testing.T) {
	archive := makeBatchZIP(t,
		batchZIPEntry{name: "orders/parent.json", content: parentWithChild},
		batchZIPEntry{name: "shared/customer.json", content: `{}`},
	)
	git := newSharedImportGit(t, []sharedImportStep{
		{call: "check repository"},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "read " + initialHead + " " + sharedChildPath, file: entity.GitFile{Content: []byte(`{}`)}},
		{call: "version " + initialHead + " " + sharedChildPath, sha: childSHA},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "ancestor " + childSHA + " " + initialHead, reachable: true},
		{call: "read " + initialHead + " " + sharedParentPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "write " + sharedBranch + " " + sharedParentPath, commit: entity.GitCommit{SHA: parentSHA, ParentSHA: initialHead}},
		{call: "branch " + sharedBranch, sha: parentSHA},
	})
	request := entity.BatchImportRequest{Namespace: "dev", Archive: archive}
	got, err := NewFlows("gitlab", sharedRepository, git).ImportBatch(t.Context(), request, "/", len(archive), entity.DefaultBatchFlowSize)
	want := entity.BatchImportResponse{
		Provider: "gitlab", Repository: sharedRepository, BranchName: sharedBranch, Status: entity.BatchStatusSucceeded,
		Results: []entity.BatchFlowResult{
			{Path: sharedParentPath, Status: entity.BatchFlowStatusCommitted, CommitSHA: parentSHA},
			{Path: sharedChildPath, Status: entity.BatchFlowStatusUnchanged, CommitSHA: childSHA},
		},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ImportBatch() = %s, %v; want %s, nil", batchResponseJSON(t, got), err, batchResponseJSON(t, want))
	}
	if len(git.writes) != 1 || git.writes[0].path != sharedParentPath {
		t.Fatalf("Git writes = %+v, want one parent write", git.writes)
	}
	assertBatchChildReference(t, git.writes[0], childSHA)
}

func TestImportBatchResolvesChildOutsideArchive(t *testing.T) {
	archive := makeBatchZIP(t, batchZIPEntry{name: "orders/parent.json", content: parentWithChild})
	git := newSharedImportGit(t, []sharedImportStep{
		{call: "check repository"},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "metadata " + initialHead + " " + sharedChildPath},
		{call: "version " + initialHead + " " + sharedChildPath, sha: childSHA},
		{call: "read " + initialHead + " " + sharedParentPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "write " + sharedBranch + " " + sharedParentPath, commit: entity.GitCommit{SHA: parentSHA, ParentSHA: initialHead}},
		{call: "branch " + sharedBranch, sha: parentSHA},
	})
	request := entity.BatchImportRequest{Namespace: "dev", Archive: archive}
	got, err := NewFlows("gitlab", sharedRepository, git).ImportBatch(t.Context(), request, "/", len(archive), entity.DefaultBatchFlowSize)
	want := entity.BatchImportResponse{
		Provider: "gitlab", Repository: sharedRepository, BranchName: sharedBranch, Status: entity.BatchStatusSucceeded,
		Results: []entity.BatchFlowResult{{Path: sharedParentPath, Status: entity.BatchFlowStatusCommitted, CommitSHA: parentSHA}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ImportBatch() = %s, %v; want %s, nil", batchResponseJSON(t, got), err, batchResponseJSON(t, want))
	}
	if len(git.writes) != 1 || git.writes[0].path != sharedParentPath {
		t.Fatalf("Git writes = %+v, want one parent write", git.writes)
	}
	assertBatchChildReference(t, git.writes[0], childSHA)
}

func TestImportBatchRejectsInvalidRequestBeforeGitCalls(t *testing.T) {
	validArchive := makeBatchZIP(t, batchZIPEntry{name: "shared/customer.json", content: `{}`})
	invalidJSONArchive := makeBatchZIP(t, batchZIPEntry{name: "shared/customer.json", content: `[]`})
	cycleArchive := makeBatchZIP(t,
		batchZIPEntry{name: "orders/parent.json", content: parentWithChild},
		batchZIPEntry{name: "shared/customer.json", content: `{"versionedFlowCoordinates":{"bucketId":"orders","flowId":"parent"}}`},
	)
	tests := []struct {
		name    string
		request entity.BatchImportRequest
		maxSize int
		cause   error
	}{
		{"invalid namespace", entity.BatchImportRequest{Namespace: "invalid/namespace", Archive: validArchive}, len(validArchive), entity.ErrInvalidFlowRequest},
		{"invalid ZIP", entity.BatchImportRequest{Namespace: "dev", Archive: []byte("not a ZIP")}, len(validArchive), entity.ErrInvalidArchive},
		{"invalid flow JSON", entity.BatchImportRequest{Namespace: "dev", Archive: invalidJSONArchive}, len(invalidJSONArchive), entity.ErrInvalidFlowFile},
		{"archive size exceeded", entity.BatchImportRequest{Namespace: "dev", Archive: validArchive}, len(validArchive) - 1, entity.ErrArchiveLimitExceeded},
		{"dependency cycle", entity.BatchImportRequest{Namespace: "dev", Archive: cycleArchive}, len(cycleArchive), entity.ErrInvalidFlowDependencies},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			git := newSharedImportGit(t, nil)
			got, err := NewFlows("gitlab", sharedRepository, git).ImportBatch(t.Context(), tt.request, "/", tt.maxSize, entity.DefaultBatchFlowSize)
			if !errors.Is(err, tt.cause) || !reflect.DeepEqual(got, entity.BatchImportResponse{}) {
				t.Errorf("ImportBatch() = %s, %v; want empty response and %v", batchResponseJSON(t, got), err, tt.cause)
			}
		})
	}
}

func TestImportBatchRejectsRewrittenVerifiedTipBetweenFlows(t *testing.T) {
	const firstPath = "nifi/versioned-flows/billing/flow.json"
	archive := makeBatchZIP(t,
		batchZIPEntry{name: "billing/flow.json", content: `{}`},
		batchZIPEntry{name: "orders/parent.json", content: `{}`},
	)
	git := newSharedImportGit(t, []sharedImportStep{
		{call: "check repository"},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "read " + initialHead + " " + firstPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "write " + sharedBranch + " " + firstPath, commit: entity.GitCommit{SHA: childSHA, ParentSHA: initialHead}},
		{call: "branch " + sharedBranch, sha: advancedHead},
		{call: "ancestor " + childSHA + " " + advancedHead, reachable: true},
		{call: "branch " + sharedBranch, sha: parentSHA},
		{call: "ancestor " + advancedHead + " " + parentSHA, reachable: false},
	})
	got, err := NewFlows("gitlab", sharedRepository, git).ImportBatch(t.Context(), entity.BatchImportRequest{
		Namespace: "dev", Archive: archive,
	}, "/", len(archive), entity.DefaultBatchFlowSize)
	want := entity.BatchImportResponse{
		Provider: "gitlab", Repository: sharedRepository, BranchName: sharedBranch, Status: entity.BatchStatusPartiallySucceeded,
		Code: "TARGET_BRANCH_CHANGED", Message: "The verified Git snapshot or confirmed import commit is no longer reachable from the target branch. Retry the import.",
		Results: []entity.BatchFlowResult{
			{Path: firstPath, Status: entity.BatchFlowStatusCommitted, CommitSHA: childSHA},
			{Path: sharedParentPath, Status: entity.BatchFlowStatusSkipped, Error: &entity.BatchFlowError{
				Code: "TARGET_BRANCH_CHANGED", Message: "The verified Git snapshot or confirmed import commit is no longer reachable from the target branch. Retry the import.",
			}},
		},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("ImportBatch() = %s, %v; want %s, nil", batchResponseJSON(t, got), err, batchResponseJSON(t, want))
	}
}

func TestImportBatchAcceptsAdvanceFromLatestVerifiedTip(t *testing.T) {
	const firstPath = "nifi/versioned-flows/billing/flow.json"
	archive := makeBatchZIP(t,
		batchZIPEntry{name: "billing/flow.json", content: `{}`},
		batchZIPEntry{name: "orders/parent.json", content: `{}`},
	)
	git := newSharedImportGit(t, []sharedImportStep{
		{call: "check repository"},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "read " + initialHead + " " + firstPath, file: entity.GitFile{Content: []byte(`{}`)}},
		{call: "version " + initialHead + " " + firstPath, sha: childSHA},
		{call: "branch " + sharedBranch, sha: advancedHead},
		{call: "ancestor " + initialHead + " " + advancedHead, reachable: true},
		{call: "branch " + sharedBranch, sha: parentSHA},
		{call: "ancestor " + advancedHead + " " + parentSHA, reachable: true},
		{call: "read " + parentSHA + " " + sharedParentPath, file: entity.GitFile{Content: []byte(`{}`)}},
		{call: "version " + parentSHA + " " + sharedParentPath, sha: externalSHA},
		{call: "branch " + sharedBranch, sha: parentSHA},
	})
	got, err := NewFlows("gitlab", sharedRepository, git).ImportBatch(t.Context(), entity.BatchImportRequest{
		Namespace: "dev", Archive: archive,
	}, "/", len(archive), entity.DefaultBatchFlowSize)
	want := entity.BatchImportResponse{
		Provider: "gitlab", Repository: sharedRepository, BranchName: sharedBranch, Status: entity.BatchStatusSucceeded,
		Results: []entity.BatchFlowResult{
			{Path: firstPath, Status: entity.BatchFlowStatusUnchanged, CommitSHA: childSHA},
			{Path: sharedParentPath, Status: entity.BatchFlowStatusUnchanged, CommitSHA: externalSHA},
		},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("ImportBatch() = %s, %v; want %s, nil", batchResponseJSON(t, got), err, batchResponseJSON(t, want))
	}
}

func assertBatchChildReference(t *testing.T, write sharedImportWrite, sha string) {
	t.Helper()
	var stored struct {
		Coordinates map[string]string `json:"versionedFlowCoordinates"`
	}
	if err := json.Unmarshal(write.content, &stored); err != nil {
		t.Fatalf("decode written flow %q: %v", write.path, err)
	}
	want := map[string]string{"bucketId": "shared", "flowId": "customer", "branch": sharedBranch, "version": sha}
	if !reflect.DeepEqual(stored.Coordinates, want) {
		t.Errorf("written child coordinates at %q = %v, want %v", write.path, stored.Coordinates, want)
	}
}
