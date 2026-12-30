package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"testing"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
)

const (
	sharedRepository = "platform/data/nifi-flows"
	sharedBranch     = "nifi-dev"
	sharedParentPath = "nifi/versioned-flows/orders/parent.json"
	sharedChildPath  = "nifi/versioned-flows/shared/customer.json"
	externalPath     = "nifi/versioned-flows/external/lookup.json"
	initialHead      = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	advancedHead     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	childSHA         = "cccccccccccccccccccccccccccccccccccccccc"
	parentSHA        = "dddddddddddddddddddddddddddddddddddddddd"
	externalSHA      = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	newExternalSHA   = "ffffffffffffffffffffffffffffffffffffffff"
	parentWithChild  = `{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"customer","branch":"old","version":"old","storageLocation":"source"}}`
)

func TestImportFlowUsesBatchVersionAndResolvesExternalOnRetry(t *testing.T) {
	const original = `{"groups":[
		{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"customer","branch":"old","version":"old","storageLocation":"source"}},
		{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"customer"}},
		{"versionedFlowCoordinates":{"bucketId":"external","flowId":"lookup","branch":"old","version":"old","storageLocation":"source"}}]}`
	git := newSharedImportGit(t, []sharedImportStep{
		{call: "ancestor " + childSHA + " " + initialHead, reachable: true},
		{call: "metadata " + initialHead + " " + externalPath},
		{call: "version " + initialHead + " " + externalPath, sha: externalSHA},
		{call: "read " + initialHead + " " + sharedParentPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: advancedHead},
		{call: "ancestor " + initialHead + " " + advancedHead, reachable: true},
		{call: "ancestor " + childSHA + " " + advancedHead, reachable: true},
		{call: "metadata " + advancedHead + " " + externalPath},
		{call: "version " + advancedHead + " " + externalPath, sha: newExternalSHA},
		{call: "read " + advancedHead + " " + sharedParentPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: advancedHead},
		{call: "write " + sharedBranch + " " + sharedParentPath, commit: entity.GitCommit{SHA: parentSHA, ParentSHA: advancedHead}},
		{call: "branch " + sharedBranch, sha: parentSHA},
	})
	service := NewFlows("gitlab", sharedRepository, git)
	target := sharedImportTarget()
	versions := map[string]string{sharedChildPath: childSHA, sharedParentPath: ""}
	got, err := service.importFlow(t.Context(), target, []byte(original), initialHead, versions)
	want := target
	want.CommitSHA, want.CommitCreated = parentSHA, true
	if err != nil || got.response != want || got.verifiedHead != parentSHA {
		t.Fatalf("importFlow() = %+v, %v; want response %+v and verified head %q", got, err, want, parentSHA)
	}
	var stored struct {
		Groups []struct {
			Coordinates map[string]string `json:"versionedFlowCoordinates"`
		} `json:"groups"`
	}
	if len(git.writes) != 1 {
		t.Fatalf("Git writes = %d, want 1", len(git.writes))
	}
	if err := json.Unmarshal(git.writes[0].content, &stored); err != nil {
		t.Fatalf("decode written flow: %v", err)
	}
	var coordinates []map[string]string
	for _, group := range stored.Groups {
		coordinates = append(coordinates, group.Coordinates)
	}
	wantCoordinates := []map[string]string{
		{"bucketId": "shared", "flowId": "customer", "branch": sharedBranch, "version": childSHA},
		{"bucketId": "shared", "flowId": "customer", "branch": sharedBranch, "version": childSHA},
		{"bucketId": "external", "flowId": "lookup", "branch": sharedBranch, "version": newExternalSHA},
	}
	if !reflect.DeepEqual(coordinates, wantCoordinates) {
		t.Errorf("written child coordinates = %v, want %v", coordinates, wantCoordinates)
	}
}

func TestImportFlowReusesMatchingParentVersion(t *testing.T) {
	const stored = `{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"customer","branch":"nifi-dev","version":"` + childSHA + `"}}`
	git := newSharedImportGit(t, []sharedImportStep{
		{call: "ancestor " + childSHA + " " + initialHead, reachable: true},
		{call: "read " + initialHead + " " + sharedParentPath, file: entity.GitFile{Content: []byte(stored)}},
		{call: "version " + initialHead + " " + sharedParentPath, sha: parentSHA},
		{call: "branch " + sharedBranch, sha: initialHead},
	})
	service := NewFlows("gitlab", sharedRepository, git)
	target := sharedImportTarget()
	got, err := service.importFlow(t.Context(), target, []byte(parentWithChild), initialHead, map[string]string{sharedChildPath: childSHA})
	want := target
	want.CommitSHA = parentSHA
	if err != nil || got.response != want || got.verifiedHead != initialHead {
		t.Errorf("importFlow() = %+v, %v; want response %+v and verified head %q", got, err, want, initialHead)
	}
}

func TestImportFlowRejectsUnconfirmedBatchChild(t *testing.T) {
	for _, sha := range []string{"", "invalid"} {
		t.Run("sha="+sha, func(t *testing.T) {
			git := newSharedImportGit(t, nil)
			service := NewFlows("gitlab", sharedRepository, git)
			got, err := service.importFlow(t.Context(), sharedImportTarget(), []byte(parentWithChild), initialHead,
				map[string]string{sharedChildPath: sha})
			var childError *entity.ChildReferenceError
			if got.response != (entity.FlowImportResponse{}) || !errors.Is(err, entity.ErrDependencyNotImported) || !errors.As(err, &childError) {
				t.Fatalf("importFlow() = %+v, %v; want empty response and dependency-not-imported error", got, err)
			}
			if childError.Reference["flowId"] != "customer" {
				t.Errorf("unresolved child reference = %v, want customer flow", childError.Reference)
			}
		})
	}
}

func TestImportFlowRejectsUnreachableBatchChild(t *testing.T) {
	git := newSharedImportGit(t, []sharedImportStep{
		{call: "ancestor " + childSHA + " " + initialHead, reachable: false},
	})
	service := NewFlows("gitlab", sharedRepository, git)
	got, err := service.importFlow(t.Context(), sharedImportTarget(), []byte(parentWithChild), initialHead,
		map[string]string{sharedChildPath: childSHA})
	if got.response != (entity.FlowImportResponse{}) || !errors.Is(err, entity.ErrTargetBranchChanged) {
		t.Errorf("importFlow() = %+v, %v; want empty response and target branch changed error", got, err)
	}
}

func TestImportFlowDistinguishesRejectedAndUnconfirmedWrites(t *testing.T) {
	writeAttempt := func(write sharedImportStep, following ...sharedImportStep) []sharedImportStep {
		write.call = "write " + sharedBranch + " " + sharedParentPath
		return append([]sharedImportStep{
			{call: "read " + initialHead + " " + sharedParentPath, err: entity.ErrGitNotFound},
			{call: "branch " + sharedBranch, sha: initialHead},
			write,
		}, following...)
	}
	sameHead := sharedImportStep{call: "branch " + sharedBranch, sha: initialHead}
	newHead := sharedImportStep{call: "branch " + sharedBranch, sha: advancedHead}
	rateLimited := sharedImportStep{call: "branch " + sharedBranch, err: entity.ErrGitRateLimited}
	deletedBranch := sharedImportStep{call: "branch " + sharedBranch, err: entity.ErrGitNotFound}
	writeRejected := sharedImportStep{err: &entity.GitHTTPError{Status: http.StatusConflict}}
	writeUnconfirmed := sharedImportStep{err: &entity.GitHTTPError{Status: http.StatusBadGateway}}
	writeAcknowledged := sharedImportStep{commit: entity.GitCommit{SHA: parentSHA, ParentSHA: initialHead}}
	requestError := errors.New("could not build request")
	tests := []struct {
		name         string
		steps        []sharedImportStep
		cause        error
		unconfirmed  bool
		verifiedHead string
	}{
		{
			name: "read failed before write", steps: []sharedImportStep{{call: "read " + initialHead + " " + sharedParentPath, err: entity.ErrGitProvider}},
			cause: entity.ErrGitProvider, verifiedHead: initialHead,
		},
		{
			name: "write request not sent", steps: writeAttempt(sharedImportStep{err: &entity.GitRequestNotSentError{Cause: requestError}}),
			cause: requestError, verifiedHead: initialHead,
		},
		{
			name: "provider rejected write", steps: writeAttempt(writeRejected, sameHead),
			cause: entity.ErrGitProvider, verifiedHead: initialHead,
		},
		{
			name: "provider rejected oversized write", steps: writeAttempt(sharedImportStep{err: &entity.GitHTTPError{Status: http.StatusRequestEntityTooLarge}}, sameHead),
			cause: entity.ErrGitProvider, verifiedHead: initialHead,
		},
		{
			name: "rate limit rejected write", steps: writeAttempt(sharedImportStep{err: entity.ErrGitRateLimited}),
			cause: entity.ErrGitRateLimited, verifiedHead: initialHead,
		},
		{
			name: "write timeout without matching file", steps: writeAttempt(sharedImportStep{err: context.DeadlineExceeded}, sameHead),
			cause: context.DeadlineExceeded, unconfirmed: true, verifiedHead: initialHead,
		},
		{
			name: "request timeout status", steps: writeAttempt(sharedImportStep{err: &entity.GitHTTPError{Status: http.StatusRequestTimeout}}, sameHead),
			cause: entity.ErrGitProvider, unconfirmed: true, verifiedHead: initialHead,
		},
		{
			name: "write response lacks valid SHA", steps: writeAttempt(sharedImportStep{commit: entity.GitCommit{SHA: "invalid"}}, sameHead),
			cause: entity.ErrGitProvider, unconfirmed: true, verifiedHead: initialHead,
		},
		{
			name: "rate limit prevents confirming ambiguous write", steps: writeAttempt(writeUnconfirmed, rateLimited),
			cause: entity.ErrGitRateLimited, unconfirmed: true, verifiedHead: initialHead,
		},
		{
			name: "rate limit prevents verifying acknowledged commit", steps: writeAttempt(writeAcknowledged, rateLimited),
			cause: entity.ErrGitRateLimited, unconfirmed: true, verifiedHead: initialHead,
		},
		{
			name: "branch deleted after acknowledged commit", steps: writeAttempt(writeAcknowledged, deletedBranch),
			cause: entity.ErrTargetBranchChanged, verifiedHead: initialHead,
		},
		{
			name: "branch deleted after ambiguous write", steps: writeAttempt(writeUnconfirmed, deletedBranch),
			cause: entity.ErrTargetBranchChanged, unconfirmed: true, verifiedHead: initialHead,
		},
		{
			name: "ambiguous write followed by branch rewrite",
			steps: writeAttempt(writeUnconfirmed, newHead,
				sharedImportStep{call: "ancestor " + initialHead + " " + advancedHead, reachable: false}),
			cause: entity.ErrTargetBranchChanged, unconfirmed: true, verifiedHead: initialHead,
		},
		{
			name: "ambiguous write with different stored content is never retried",
			steps: writeAttempt(writeUnconfirmed, newHead,
				sharedImportStep{call: "ancestor " + initialHead + " " + advancedHead, reachable: true},
				sharedImportStep{call: "read " + advancedHead + " " + sharedParentPath, file: entity.GitFile{Content: []byte(`{"different":true}`)}}),
			cause: entity.ErrGitProvider, unconfirmed: true, verifiedHead: advancedHead,
		},
		{
			name: "known rejection followed by failed retry retains newer snapshot",
			steps: writeAttempt(writeRejected, newHead,
				sharedImportStep{call: "ancestor " + initialHead + " " + advancedHead, reachable: true},
				sharedImportStep{call: "read " + advancedHead + " " + sharedParentPath, err: entity.ErrGitNotFound},
				sharedImportStep{call: "read " + advancedHead + " " + sharedParentPath, err: entity.ErrGitProvider}),
			cause: entity.ErrGitProvider, verifiedHead: advancedHead,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			git := newSharedImportGit(t, tt.steps)
			got, err := NewFlows("gitlab", sharedRepository, git).importFlow(t.Context(), sharedImportTarget(), []byte(`{}`), initialHead, nil)
			var unknown *entity.UnconfirmedFlowWriteError
			if !errors.Is(err, tt.cause) || errors.As(err, &unknown) != tt.unconfirmed {
				t.Errorf("importFlow() error = %v (unconfirmed: %t), want %v (unconfirmed: %t)", err, unknown != nil, tt.cause, tt.unconfirmed)
			}
			if got.response != (entity.FlowImportResponse{}) || got.verifiedHead != tt.verifiedHead {
				t.Errorf("importFlow() = %+v, want empty response and verified head %q", got, tt.verifiedHead)
			}
		})
	}
}

func TestImportFlowRecoversMatchingVersionAfterUnconfirmedWrite(t *testing.T) {
	git := newSharedImportGit(t, []sharedImportStep{
		{call: "read " + initialHead + " " + sharedParentPath, err: entity.ErrGitNotFound},
		{call: "branch " + sharedBranch, sha: initialHead},
		{call: "write " + sharedBranch + " " + sharedParentPath, err: context.DeadlineExceeded},
		{call: "branch " + sharedBranch, sha: advancedHead},
		{call: "ancestor " + initialHead + " " + advancedHead, reachable: true},
		{call: "read " + advancedHead + " " + sharedParentPath, file: entity.GitFile{Content: []byte(`{}`)}},
		{call: "version " + advancedHead + " " + sharedParentPath, sha: parentSHA},
		{call: "branch " + sharedBranch, sha: externalSHA},
		{call: "ancestor " + advancedHead + " " + externalSHA, reachable: true},
	})
	got, err := NewFlows("gitlab", sharedRepository, git).importFlow(t.Context(), sharedImportTarget(), []byte(`{}`), initialHead, nil)
	want := sharedImportTarget()
	want.CommitSHA = parentSHA
	if err != nil || got.response != want || got.verifiedHead != externalSHA {
		t.Errorf("importFlow() = %+v, %v; want unchanged version %+v and verified head %q", got, err, want, externalSHA)
	}
}

func sharedImportTarget() entity.FlowImportResponse {
	return entity.FlowImportResponse{Provider: "gitlab", Repository: sharedRepository, BranchName: sharedBranch, Path: sharedParentPath}
}

type sharedImportStep struct {
	call      string
	file      entity.GitFile
	sha       string
	commit    entity.GitCommit
	reachable bool
	err       error
	after     func()
}

type sharedImportGit struct {
	t      *testing.T
	steps  []sharedImportStep
	writes []sharedImportWrite
}

type sharedImportWrite struct {
	path     string
	content  []byte
	previous *entity.GitFile
}

func newSharedImportGit(t *testing.T, steps []sharedImportStep) *sharedImportGit {
	t.Helper()
	git := &sharedImportGit{t: t, steps: steps}
	t.Cleanup(func() {
		if len(git.steps) != 0 {
			t.Errorf("unexecuted Git calls: %+v", git.steps)
		}
	})
	return git
}

func (g *sharedImportGit) next(repository, call string) sharedImportStep {
	g.t.Helper()
	if repository != sharedRepository {
		g.t.Fatalf("Git repository = %q, want %q", repository, sharedRepository)
	}
	if len(g.steps) == 0 {
		g.t.Fatalf("unexpected Git call %q", call)
	}
	step := g.steps[0]
	g.steps = g.steps[1:]
	if call != step.call {
		g.t.Fatalf("Git call = %q, want %q", call, step.call)
	}
	if step.after != nil {
		step.after()
	}
	return step
}

func (g *sharedImportGit) CheckRepository(_ context.Context, repository string) error {
	return g.next(repository, "check repository").err
}

func (g *sharedImportGit) BranchSHA(_ context.Context, repository, branch string) (string, error) {
	step := g.next(repository, "branch "+branch)
	return step.sha, step.err
}

func (g *sharedImportGit) CreateBranch(_ context.Context, repository, branch, head string) (string, error) {
	step := g.next(repository, "create branch "+branch+" "+head)
	return step.sha, step.err
}

func (g *sharedImportGit) ReadFile(_ context.Context, repository, ref, path string) (entity.GitFile, error) {
	step := g.next(repository, "read "+ref+" "+path)
	return step.file, step.err
}

func (g *sharedImportGit) FileMetadata(_ context.Context, repository, ref, path string) (entity.GitFile, error) {
	step := g.next(repository, "metadata "+ref+" "+path)
	return step.file, step.err
}

func (g *sharedImportGit) FileVersion(_ context.Context, repository, ref, path string, _ entity.GitFile) (string, error) {
	step := g.next(repository, "version "+ref+" "+path)
	return step.sha, step.err
}

func (g *sharedImportGit) WriteFile(_ context.Context, repository, branch, path, _ string, data []byte, previous *entity.GitFile) (entity.GitCommit, error) {
	step := g.next(repository, "write "+branch+" "+path)
	g.writes = append(g.writes, sharedImportWrite{path: path, content: data, previous: previous})
	return step.commit, step.err
}

func (g *sharedImportGit) IsAncestor(_ context.Context, repository, ancestor, descendant string) (bool, error) {
	step := g.next(repository, "ancestor "+ancestor+" "+descendant)
	return step.reachable, step.err
}
