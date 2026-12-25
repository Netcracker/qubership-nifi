package entity

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestBatchFlowResultJSON(t *testing.T) {
	const path = "nifi/versioned-flows/orders/parent.json"
	const sha = "1a2e8e44e7d89e159c0924d4136a0d2330f673ba"
	tests := []struct {
		name   string
		result BatchFlowResult
		want   string
	}{
		{
			name:   "committed",
			result: BatchFlowResult{Path: path, Status: BatchFlowStatusCommitted, CommitSHA: sha},
			want:   `{"path":"nifi/versioned-flows/orders/parent.json","status":"committed","commitSha":"1a2e8e44e7d89e159c0924d4136a0d2330f673ba"}`,
		},
		{
			name:   "unchanged",
			result: BatchFlowResult{Path: path, Status: BatchFlowStatusUnchanged, CommitSHA: sha},
			want:   `{"path":"nifi/versioned-flows/orders/parent.json","status":"unchanged","commitSha":"1a2e8e44e7d89e159c0924d4136a0d2330f673ba"}`,
		},
		{
			name: "failed",
			result: BatchFlowResult{Path: path, Status: BatchFlowStatusFailed,
				Error: &BatchFlowError{Code: "TARGET_PATH_CONFLICT", Message: "Destination is not a regular file."}},
			want: `{"path":"nifi/versioned-flows/orders/parent.json","status":"failed",
				"error":{"code":"TARGET_PATH_CONFLICT","message":"Destination is not a regular file."}}`,
		},
		{
			name: "skipped",
			result: BatchFlowResult{Path: path, Status: BatchFlowStatusSkipped,
				Error: &BatchFlowError{Code: "DEPENDENCY_NOT_IMPORTED", Message: "Child flow was not imported."}},
			want: `{"path":"nifi/versioned-flows/orders/parent.json","status":"skipped",
				"error":{"code":"DEPENDENCY_NOT_IMPORTED","message":"Child flow was not imported."}}`,
		},
		{
			name: "skipped with missing external child",
			result: BatchFlowResult{Path: path, Status: BatchFlowStatusSkipped,
				Error: &BatchFlowError{Code: "CHILD_FLOW_NOT_FOUND", Message: "Could not find the referenced child flow.",
					ChildReference: map[string]any{"bucketId": "shared", "flowId": "child"}}},
			want: `{"path":"nifi/versioned-flows/orders/parent.json","status":"skipped",
				"error":{"code":"CHILD_FLOW_NOT_FOUND","message":"Could not find the referenced child flow.",
				"childReference":{"bucketId":"shared","flowId":"child"}}}`,
		},
		{
			name: "unknown",
			result: BatchFlowResult{Path: path, Status: BatchFlowStatusUnknown,
				Error: &BatchFlowError{Code: "PROVIDER_ERROR", Message: "Write could not be confirmed."}},
			want: `{"path":"nifi/versioned-flows/orders/parent.json","status":"unknown",
				"error":{"code":"PROVIDER_ERROR","message":"Write could not be confirmed."}}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertBatchJSON(t, tt.result, tt.want)
		})
	}
}

func TestBatchImportResponseJSON(t *testing.T) {
	const childPath = "nifi/versioned-flows/shared/child.json"
	const parentPath = "nifi/versioned-flows/orders/parent.json"
	const sha = "1a2e8e44e7d89e159c0924d4136a0d2330f673ba"
	committed := BatchFlowResult{Path: childPath, Status: BatchFlowStatusCommitted, CommitSHA: sha}
	failed := BatchFlowResult{Path: parentPath, Status: BatchFlowStatusFailed,
		Error: &BatchFlowError{Code: "TARGET_PATH_CONFLICT", Message: "Destination is not a regular file."}}
	unknown := BatchFlowResult{Path: parentPath, Status: BatchFlowStatusUnknown,
		Error: &BatchFlowError{Code: "PROVIDER_ERROR", Message: "Write could not be confirmed."}}
	tests := []struct {
		name    string
		status  BatchStatus
		results []BatchFlowResult
		code    string
		message string
		want    string
	}{
		{
			name: "succeeded", status: BatchStatusSucceeded, results: []BatchFlowResult{committed},
			want: `{"provider":"gitlab","repository":"platform/data/nifi-flows","branchName":"nifi-dev","status":"succeeded",
				"results":[{"path":"nifi/versioned-flows/shared/child.json","status":"committed",
					"commitSha":"1a2e8e44e7d89e159c0924d4136a0d2330f673ba"}]}`,
		},
		{
			name: "partially_succeeded", status: BatchStatusPartiallySucceeded, results: []BatchFlowResult{failed, committed},
			want: `{"provider":"gitlab","repository":"platform/data/nifi-flows","branchName":"nifi-dev","status":"partially_succeeded",
				"results":[{"path":"nifi/versioned-flows/orders/parent.json","status":"failed",
					"error":{"code":"TARGET_PATH_CONFLICT","message":"Destination is not a regular file."}},
					{"path":"nifi/versioned-flows/shared/child.json","status":"committed",
					"commitSha":"1a2e8e44e7d89e159c0924d4136a0d2330f673ba"}]}`,
		},
		{
			name: "failed", status: BatchStatusFailed, results: []BatchFlowResult{failed},
			code: "BATCH_IMPORT_FAILED", message: "No flow was imported.",
			want: `{"provider":"gitlab","repository":"platform/data/nifi-flows","branchName":"nifi-dev","status":"failed",
				"code":"BATCH_IMPORT_FAILED","message":"No flow was imported.",
				"results":[{"path":"nifi/versioned-flows/orders/parent.json","status":"failed",
					"error":{"code":"TARGET_PATH_CONFLICT","message":"Destination is not a regular file."}}]}`,
		},
		{
			name: "unknown", status: BatchStatusUnknown, results: []BatchFlowResult{unknown, committed},
			code: "PROVIDER_ERROR", message: "Some writes could not be confirmed.",
			want: `{"provider":"gitlab","repository":"platform/data/nifi-flows","branchName":"nifi-dev","status":"unknown",
				"code":"PROVIDER_ERROR","message":"Some writes could not be confirmed.",
				"results":[{"path":"nifi/versioned-flows/orders/parent.json","status":"unknown",
					"error":{"code":"PROVIDER_ERROR","message":"Write could not be confirmed."}},
					{"path":"nifi/versioned-flows/shared/child.json","status":"committed",
					"commitSha":"1a2e8e44e7d89e159c0924d4136a0d2330f673ba"}]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertBatchJSON(t, BatchImportResponse{
				Provider: "gitlab", Repository: "platform/data/nifi-flows", BranchName: "nifi-dev",
				Status: tt.status, Results: tt.results, Code: tt.code, Message: tt.message,
			}, tt.want)
		})
	}
}

func assertBatchJSON(t *testing.T, value any, wantJSON string) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("json.Marshal(%+v): %v", value, err)
	}
	var got, want any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("decode actual JSON: %v", err)
	}
	if err := json.Unmarshal([]byte(wantJSON), &want); err != nil {
		t.Fatalf("decode expected JSON: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("json.Marshal(%+v) = %s, want %s", value, data, wantJSON)
	}
}
