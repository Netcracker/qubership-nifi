package controller

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/gitprovider"
	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/service"
	"github.com/gofiber/fiber/v2"
	"github.com/valyala/fasthttp"
)

const (
	importURL      = "/api/v1/flow/import/orders/parent?namespace=dev"
	importTarget   = "nifi-dev"
	importPath     = "nifi/versioned-flows/orders/parent.json"
	importHead     = "1111111111111111111111111111111111111111"
	importNext     = "2222222222222222222222222222222222222222"
	importChild    = "3333333333333333333333333333333333333333"
	importChildTwo = "4444444444444444444444444444444444444444"
	importBlob     = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
)

type importFixture struct {
	provider   string
	repository string
	storage    string
}

var importFixtures = []importFixture{
	{"github", "owner/repo", "git@github.com:elsewhere/child.git"},
	{"gitlab", "group/sub/repo", "https://gitlab.example.com/another/group/child.git"},
}

type importStep struct {
	method         string
	path           string
	query          url.Values
	status         int
	body           string
	streamBody     func(io.Writer) error
	headers        map[string]string
	writeJSON      string
	writeMessage   string
	writePath      string
	writeSize      int
	writeBlobSHA   string
	update         bool
	previousBlob   string
	previousCommit string
	accept         string
}

func (f importFixture) base(repository string) string {
	if f.provider == "github" {
		return "/repos/" + repository
	}
	return "/projects/" + strings.ReplaceAll(repository, "/", "%2F")
}

func (f importFixture) repositoryStep(repository string, status int) importStep {
	return importStep{method: "GET", path: f.base(repository), status: status, body: "{}"}
}

func (f importFixture) branchStep(repository, branch, sha string, status int) importStep {
	body := fmt.Sprintf(`{"name":%q,"commit":{"sha":%q}}`, branch, sha)
	base := f.base(repository)
	if f.provider == "gitlab" {
		base += "/repository"
		body = fmt.Sprintf(`{"name":%q,"commit":{"id":%q}}`, branch, sha)
	}
	return importStep{method: "GET", path: base + "/branches/" + branch, status: status, body: body}
}

func (f importFixture) head(sha string) importStep {
	return f.branchStep(f.repository, importTarget, sha, http.StatusOK)
}

func (f importFixture) begin() []importStep {
	return []importStep{f.repositoryStep(f.repository, 200), f.head(importHead)}
}

func jsonText(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return string(data)
}

func githubTreeEntry(name, kind, mode, sha string) string {
	return fmt.Sprintf(`{"tree":[{"path":%q,"type":%q,"mode":%q,"sha":%q}],"truncated":false}`, name, kind, mode, sha)
}

func gitlabTreeEntry(path, name, kind, mode, id string) string {
	return fmt.Sprintf(`[{"path":%q,"name":%q,"type":%q,"mode":%q,"id":%q}]`, path, name, kind, mode, id)
}

func (f importFixture) read(repository, ref, bucket, name, content, lastCommit, kind string) []importStep {
	return f.fileSteps(repository, ref, bucket, name, content, lastCommit, kind, false)
}

func (f importFixture) childRead(repository, ref, bucket, name, content, lastCommit, kind string) []importStep {
	return f.fileSteps(repository, ref, bucket, name, content, lastCommit, kind, true)
}

func (f importFixture) fileSteps(repository, ref, bucket, name, content, lastCommit, kind string, metadataOnly bool) []importStep {
	base := f.base(repository)
	fileName := name + ".json"
	parent := "nifi/versioned-flows/" + bucket
	path := parent + "/" + fileName
	encoded := base64.StdEncoding.EncodeToString([]byte(content))
	blob := testBlobSHA(content)
	query := url.Values{"ref": {ref}}
	if f.provider == "github" {
		filePath := "/contents/nifi/versioned-flows/" + url.PathEscape(bucket) + "/" + url.PathEscape(fileName)
		dirPath := "/contents/nifi/versioned-flows/" + url.PathEscape(bucket)
		file := importStep{method: "GET", path: base + filePath, query: query, status: 404, body: `{"message":"Not Found"}`, accept: "application/vnd.github.object+json"}
		dir := importStep{method: "GET", path: base + dirPath, query: query, status: 200, body: `{"type":"dir","entries":[]}`, accept: "application/vnd.github.object+json"}
		if kind == "tree" {
			file.status = 200
			file.body = `{"type":"dir","entries":[]}`
			return []importStep{file}
		}
		if kind == "" {
			return []importStep{file, dir}
		}
		file.status = 200
		encoding := "base64"
		if len(content) > 1<<20 {
			encoding, encoded = "none", ""
		}
		file.body = fmt.Sprintf(`{"type":"file","path":%q,"sha":%q,"size":%d,"encoding":%q,"content":%q}`, path, blob, len(content), encoding, encoded)
		dir.body = fmt.Sprintf(`{"type":"dir","entries":[{"type":"file","path":%q,"sha":%q}]}`, path, blob)
		steps := []importStep{file, dir}
		if encoding == "none" && !metadataOnly {
			steps = append(steps, importStep{method: "GET", path: base + "/git/blobs/" + blob, status: 200,
				body: fmt.Sprintf(`{"sha":%q,"encoding":"base64","content":%q,"size":%d}`, blob, base64.StdEncoding.EncodeToString([]byte(content)), len(content))})
		}
		return steps
	}
	base += "/repository"
	file := importStep{method: "GET", path: base + "/files/" + url.PathEscape(path), query: query, status: 404, body: `{"message":"404 File Not Found"}`}
	if metadataOnly {
		file.method = "HEAD"
		file.body = ""
	}
	tree := importStep{method: "GET", path: base + "/tree", query: url.Values{"ref": {ref}, "path": {parent}, "per_page": {"100"}, "page": {"1"}}, status: 200, body: gitlabTreeEntry(parent+"/other.json", "other.json", "blob", "100644", importBlob)}
	switch kind {
	case "tree":
		tree.body = gitlabTreeEntry(path, fileName, "tree", "040000", testTreeSHA(repository, ref, path))
	case "blob":
		tree.body = gitlabTreeEntry(path, fileName, "blob", "100644", blob)
		file.status = 200
		if metadataOnly {
			file.headers = map[string]string{"X-Gitlab-File-Path": path, "X-Gitlab-Blob-Id": blob,
				"X-Gitlab-Commit-Id": ref, "X-Gitlab-Last-Commit-Id": lastCommit, "X-Gitlab-Encoding": "base64"}
		} else {
			file.body = fmt.Sprintf(`{"file_path":%q,"blob_id":%q,"commit_id":%q,"last_commit_id":%q,"encoding":"base64","content":%q}`, path, blob, ref, lastCommit, encoded)
		}
	}
	return []importStep{file, tree}
}

func (f importFixture) parent(ref, content, kind string) []importStep {
	return f.read(f.repository, ref, "orders", "parent", content, ref, kind)
}

func (f importFixture) fileVersion(ref, bucket, flow, sha string) []importStep {
	if f.provider == "gitlab" {
		return nil
	}
	return []importStep{{method: "GET", path: f.base(f.repository) + "/commits",
		query:  url.Values{"sha": {ref}, "path": {"nifi/versioned-flows/" + bucket + "/" + flow + ".json"}, "per_page": {"1"}},
		status: 200, body: fmt.Sprintf(`[{"sha":%q}]`, sha)}}
}

func (f importFixture) parentVersion(ref, sha string) []importStep {
	return f.fileVersion(ref, "orders", "parent", sha)
}

func (f importFixture) commitResponse(content, sha, parent string) string {
	if f.provider == "github" {
		return fmt.Sprintf(`{"content":{"sha":%q},"commit":{"sha":%q,"parents":[{"sha":%q}]}}`, testBlobSHA(content), sha, parent)
	}
	return fmt.Sprintf(`{"id":%q,"parent_ids":[%q]}`, sha, parent)
}

func (f importFixture) write(content string, update bool, status int) importStep {
	// Most flow fixtures omit metadata. The stored JSON must contain the destination ID.
	content = strings.TrimSpace(content)
	if content == "{}" {
		content = `{"snapshotMetadata":{"flowIdentifier":"parent"}}`
	} else {
		content = strings.TrimSuffix(content, "}") + `,"snapshotMetadata":{"flowIdentifier":"parent"}}`
	}
	return f.writeExpected(content, "Import NiFi flow "+importPath, update, status)
}

func (f importFixture) writeExpected(content, message string, update bool, status int) importStep {
	method, path := "PUT", f.base(f.repository)+"/contents/"+importPath
	if f.provider == "gitlab" {
		method, path = "POST", f.base(f.repository)+"/repository/commits"
	}
	return importStep{method: method, path: path, status: status, body: f.commitResponse(content, importNext, importHead), writeJSON: content, writeMessage: message, writePath: importPath, update: update}
}

func (f importFixture) ancestor(ancestor, descendant string, reachable bool) importStep {
	base := ancestor
	if !reachable {
		base = "6666666666666666666666666666666666666666"
	}
	if f.provider == "github" {
		return importStep{method: "GET", path: f.base(f.repository) + "/compare/" + ancestor + "..." + descendant,
			query: url.Values{"per_page": {"1"}}, status: 200, body: fmt.Sprintf(`{"merge_base_commit":{"sha":%q}}`, base)}
	}
	return importStep{method: "GET", path: f.base(f.repository) + "/repository/merge_base",
		query: url.Values{"refs[]": {ancestor, descendant}}, status: 200, body: fmt.Sprintf(`{"id":%q}`, base)}
}

func (f importFixture) git(t *testing.T, steps []importStep) (service.FlowGitProvider, service.FlowGitProvider) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(calls.Add(1)) - 1
		if i >= len(steps) {
			t.Errorf("unexpected Git call %s %s", r.Method, r.URL.RequestURI())
			w.WriteHeader(500)
			return
		}
		step := steps[i]
		if r.Method != step.method || r.URL.EscapedPath() != step.path || r.URL.Query().Encode() != step.query.Encode() {
			t.Errorf("Git call %d = %s %s?%s, want %s %s?%s", i, r.Method, r.URL.EscapedPath(), r.URL.Query().Encode(), step.method, step.path, step.query.Encode())
		}
		if step.accept != "" && r.Header.Get("Accept") != step.accept {
			t.Errorf("Git Accept = %q, want %q", r.Header.Get("Accept"), step.accept)
		}
		if r.Header.Get("Authorization") != "Bearer git-token" {
			t.Errorf("Git Authorization = %q, want Bearer git-token", r.Header.Get("Authorization"))
		}
		if step.writeJSON != "" || step.writeBlobSHA != "" {
			f.assertWrite(t, r, step)
		}
		for key, value := range step.headers {
			w.Header().Set(key, value)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(step.status)
		if step.streamBody != nil {
			if err := step.streamBody(w); err != nil {
				t.Errorf("write Git provider response: %v", err)
			}
		} else {
			writeProviderResponse(t, w, step.body)
		}
	}))
	t.Cleanup(func() {
		server.Close()
		if got := int(calls.Load()); got != len(steps) {
			t.Errorf("Git API calls = %d, want %d", got, len(steps))
		}
	})
	if f.provider == "github" {
		client := gitprovider.NewGitHub(server.URL, "git-token")
		return client, client.WithoutResponseSizeLimit()
	}
	client := gitprovider.NewGitLab(server.URL, "git-token")
	return client, client.WithoutResponseSizeLimit()
}

func (f importFixture) app(t *testing.T, steps []importStep) *fiber.App {
	t.Helper()
	git, _ := f.git(t, steps)
	app := fiber.New(fiber.Config{BodyLimit: entity.MaxFlowSize, DisableStartupMessage: true, ErrorHandler: APIErrorHandler})
	RegisterFlowRoutes(app, service.NewFlows(f.provider, f.repository, git), "service-token")
	return app
}

func (f importFixture) assertWrite(t *testing.T, r *http.Request, step importStep) {
	t.Helper()
	var payload map[string]any
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		t.Errorf("decode Git write: %v", err)
		return
	}
	if payload["branch"] != importTarget {
		t.Errorf("write branch = %v, want %s", payload["branch"], importTarget)
	}
	wantMessage := step.writeMessage
	content, _ := payload["content"].(string)
	if f.provider == "github" {
		if payload["message"] != wantMessage {
			t.Errorf("GitHub message = %v, want %q", payload["message"], wantMessage)
		}
		wantSHA := any(nil)
		if step.update {
			wantSHA = step.previousBlob
		}
		if payload["sha"] != wantSHA {
			t.Errorf("GitHub sha = %v, want %v", payload["sha"], wantSHA)
		}
	} else {
		if payload["commit_message"] != wantMessage {
			t.Errorf("GitLab commit_message = %v, want %q", payload["commit_message"], wantMessage)
		}
		actions, ok := payload["actions"].([]any)
		if !ok || len(actions) != 1 {
			t.Errorf("GitLab actions = %v, want one action", payload["actions"])
			return
		}
		action, ok := actions[0].(map[string]any)
		if !ok {
			t.Errorf("GitLab action = %v, want object", actions[0])
			return
		}
		wantAction, wantLastCommit := "create", any(nil)
		if step.update {
			wantAction, wantLastCommit = "update", step.previousCommit
		}
		if action["action"] != wantAction || action["last_commit_id"] != wantLastCommit ||
			action["file_path"] != step.writePath || action["encoding"] != "base64" {
			t.Errorf("GitLab action metadata = %v, want action %s, path %s, last_commit_id %v, base64", action, wantAction, step.writePath, wantLastCommit)
		}
		content, _ = action["content"].(string)
	}
	if step.writeBlobSHA != "" {
		hash := sha1.New()
		if _, err := fmt.Fprintf(hash, "blob %d\x00", step.writeSize); err != nil {
			t.Errorf("write Git blob header: %v", err)
			return
		}
		size, err := io.Copy(hash, base64.NewDecoder(base64.StdEncoding, strings.NewReader(content)))
		blob := fmt.Sprintf("%x", hash.Sum(nil))
		if err != nil || size != int64(step.writeSize) || blob != step.writeBlobSHA {
			t.Errorf("written flow = %d bytes, blob %s, error %v; want %d bytes, blob %s, nil", size, blob, err, step.writeSize, step.writeBlobSHA)
		}
		return
	}
	data, err := base64.StdEncoding.DecodeString(content)
	if err != nil {
		t.Errorf("Git write content is not base64: %v", err)
		return
	}
	if step.writeSize != 0 && len(data) != step.writeSize {
		t.Errorf("written flow size = %d, want %d", len(data), step.writeSize)
	}
	var got, want any
	gotDecoder := json.NewDecoder(strings.NewReader(string(data)))
	gotDecoder.UseNumber()
	wantDecoder := json.NewDecoder(strings.NewReader(step.writeJSON))
	wantDecoder.UseNumber()
	if err := gotDecoder.Decode(&got); err != nil {
		t.Errorf("written content = invalid JSON: %v", err)
		return
	}
	if err := wantDecoder.Decode(&want); err != nil {
		t.Errorf("test fixture JSON: %v", err)
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("written JSON = %s, want %s", data, step.writeJSON)
	}
}

func callImport(t *testing.T, app *fiber.App, target, token, contentType, body string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	response, err := app.Test(req, -1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := response.Body.Close(); closeErr != nil {
			t.Errorf("close import response body: %v", closeErr)
		}
	})
	return response
}

func performImport(t *testing.T, app *fiber.App, body string) *http.Response {
	t.Helper()
	return callImport(t, app, importURL, "service-token", "application/json", body)
}

func (f importFixture) assertSuccess(t *testing.T, response *http.Response, sha string, created bool) {
	t.Helper()
	var result entity.FlowImportResponse
	want := entity.FlowImportResponse{Provider: f.provider, Repository: f.repository, BranchName: "nifi-dev", CommitSHA: sha, CommitCreated: created, Path: "nifi/versioned-flows/orders/parent.json"}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil || response.StatusCode != 200 || result != want {
		t.Errorf("import = HTTP %d, %+v, decode error %v; want HTTP 200, %+v", response.StatusCode, result, err, want)
	}
}

func assertImportError(t *testing.T, response *http.Response, status int, code string, reference map[string]any) string {
	t.Helper()
	var result struct {
		Code           string
		Message        string
		ChildReference map[string]any
	}
	err := json.NewDecoder(response.Body).Decode(&result)
	if err != nil || response.StatusCode != status || result.Code != code || result.Message == "" || !reflect.DeepEqual(result.ChildReference, reference) {
		t.Errorf("import error = HTTP %d, %+v, decode %v; want HTTP %d, %s, childReference %v", response.StatusCode, result, err, status, code, reference)
	}
	return result.Message
}

func TestImportCreatesUpdatesAndReusesFlow(t *testing.T) {
	const desired = `{"flowContents":{"name":"orders","processors":[{"name":"first","properties":{"Log Level":"info"}},{"name":"second","properties":{"Log Level":"debug"}}]},"unknown":9007199254740993,"amount":1.0}`
	const formatted = `{
		"amount": 1e0,
		"unknown": 9007199254740993,
		"flowContents": {
			"processors": [
				{"properties": {"Log Level": "info"}, "name": "first"},
				{"properties": {"Log Level": "debug"}, "name": "second"}
			],
			"name": "orders"
		}
	}`
	previous := strings.Replace(desired, `"Log Level":"debug"`, `"Log Level":"info"`, 1)
	const lastFileCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			t.Run("create", func(t *testing.T) {
				steps := append(f.begin(), f.parent(importHead, "", "")...)
				steps = append(steps, f.head(importHead), f.write(desired, false, 201), f.head(importNext))
				f.assertSuccess(t, performImport(t, f.app(t, steps), desired), importNext, true)
			})
			t.Run("update", func(t *testing.T) {
				steps := append(f.begin(), f.read(f.repository, importHead, "orders", "parent", previous, lastFileCommit, "blob")...)
				steps = append(steps, f.head(importHead), f.update(desired, previous, lastFileCommit, 200))
				if f.provider == "gitlab" {
					steps[len(steps)-1].status = 201
				}
				steps = append(steps, f.head(importNext))
				f.assertSuccess(t, performImport(t, f.app(t, steps), desired), importNext, true)
			})
			t.Run("semantic no-op", func(t *testing.T) {
				steps := append(f.begin(), f.read(f.repository, importHead, "orders", "parent", formatted, lastFileCommit, "blob")...)
				steps = append(steps, f.parentVersion(importHead, lastFileCommit)...)
				steps = append(steps, f.head(importHead))
				f.assertSuccess(t, performImport(t, f.app(t, steps), desired), lastFileCommit, false)
			})
			t.Run("large flow", func(t *testing.T) {
				body := jsonText(map[string]any{"flowContents": strings.Repeat("x", 2<<20)})
				steps := append(f.begin(), f.parent(importHead, body, "blob")...)
				steps = append(steps, f.parentVersion(importHead, importHead)...)
				steps = append(steps, f.head(importHead))
				f.assertSuccess(t, performImport(t, f.app(t, steps), body), importHead, false)
			})
		})
	}
}

func TestImportResolvesNestedChildrenInTargetRepository(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			child := map[string]any{"bucketId": "shared", "flowId": "one", "branch": "nifi-source", "version": importHead, "extra": "kept"}
			second := map[string]any{"bucketId": "shared", "flowId": "two", "branch": "nifi-dev", "version": importHead}
			third := map[string]any{"bucketId": "shared", "flowId": "third", "branch": "release", "version": importHead, "storageLocation": f.storage}
			body := func() string {
				return jsonText(map[string]any{"processGroups": []any{
					map[string]any{"versionedFlowCoordinates": child, "unknown": []any{map[string]any{"versionedFlowCoordinates": second}}},
					map[string]any{"versionedFlowCoordinates": third},
				}})
			}
			original := body()
			child["branch"] = "nifi-dev"
			child["version"], second["version"] = importChild, importChildTwo
			third["branch"], third["version"] = "nifi-dev", importChildTwo
			delete(third, "storageLocation")
			want := body()
			steps := f.begin()
			// The unknown nested field sorts before versionedFlowCoordinates in the first process group.
			steps = append(steps, f.childRead(f.repository, importHead, "shared", "two", `{"child":2}`, importChildTwo, "blob")...)
			steps = append(steps, f.fileVersion(importHead, "shared", "two", importChildTwo)...)
			steps = append(steps, f.childRead(f.repository, importHead, "shared", "one", `{"child":1}`, importChild, "blob")...)
			steps = append(steps, f.fileVersion(importHead, "shared", "one", importChild)...)
			steps = append(steps, f.childRead(f.repository, importHead, "shared", "third", `{"child":3}`, importChildTwo, "blob")...)
			steps = append(steps, f.fileVersion(importHead, "shared", "third", importChildTwo)...)
			steps = append(steps, f.parent(importHead, "", "")...)
			steps = append(steps, f.head(importHead), f.write(want, false, 201), f.head(importNext))
			f.assertSuccess(t, performImport(t, f.app(t, steps), original), importNext, true)
		})
	}
}

func TestImportMissingChildInConfiguredRepository(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			tests := []struct {
				name    string
				storage string
			}{
				{"without storageLocation", ""},
				{"different repository", f.storage},
				{"different Git instance", "https://unconfigured.example.com/a/b.git"},
			}
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					ref := map[string]any{"bucketId": "shared", "flowId": "lost", "branch": "nifi-source", "version": importChild, "extra": "original"}
					if tt.storage != "" {
						ref["storageLocation"] = tt.storage
					}
					steps := append(f.begin(), f.childRead(f.repository, importHead, "shared", "lost", "", "", "")...)
					message := assertImportError(t, performImport(t, f.app(t, steps), jsonText(map[string]any{"versionedFlowCoordinates": ref})), 422, "CHILD_FLOW_NOT_FOUND", ref)
					const want = "Could not find the referenced child flow on the target branch. Check that the child was imported into this namespace."
					if message != want {
						t.Errorf("import error message = %q, want %q", message, want)
					}
				})
			}
		})
	}
}

func TestImportDoesNotWriteParentWhenAnyChildIsMissing(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			found := map[string]any{"bucketId": "shared", "flowId": "found", "branch": "nifi-source", "version": importHead}
			missing := map[string]any{"bucketId": "shared", "flowId": "lost", "branch": "release", "version": importChild, "storageLocation": f.storage}
			body := jsonText(map[string]any{"processGroups": []any{
				map[string]any{"versionedFlowCoordinates": found},
				map[string]any{"versionedFlowCoordinates": missing},
			}})
			steps := append(f.begin(), f.childRead(f.repository, importHead, "shared", "found", `{"child":1}`, importChild, "blob")...)
			steps = append(steps, f.fileVersion(importHead, "shared", "found", importChild)...)
			steps = append(steps, f.childRead(f.repository, importHead, "shared", "lost", "", "", "")...)
			assertImportError(t, performImport(t, f.app(t, steps), body), 422, "CHILD_FLOW_NOT_FOUND", missing)
		})
	}
}

func TestImportRepositoryBranchAndPathErrors(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			t.Run("repository missing", func(t *testing.T) {
				assertImportError(t, performImport(t, f.app(t, []importStep{f.repositoryStep(f.repository, 404)}), `{}`), 404, "REPOSITORY_NOT_FOUND", nil)
			})
			t.Run("target branch missing", func(t *testing.T) {
				steps := []importStep{f.repositoryStep(f.repository, 200), f.branchStep(f.repository, importTarget, "", 404)}
				assertImportError(t, performImport(t, f.app(t, steps), `{}`), 404, "TARGET_BRANCH_NOT_FOUND", nil)
			})
			t.Run("target is directory", func(t *testing.T) {
				steps := append(f.begin(), f.parent(importHead, "", "tree")...)
				assertImportError(t, performImport(t, f.app(t, steps), `{}`), 409, "TARGET_PATH_CONFLICT", nil)
			})
		})
	}
}

func TestImportRequestValidation(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			tests := []struct {
				name, target, token, media, body string
				status                           int
				code                             string
			}{
				{"invalid service token", importURL, "wrong", "application/json", `{}`, 401, "UNAUTHENTICATED"},
				{"missing content type", importURL, "service-token", "", `{}`, 400, "INVALID_REQUEST"},
				{"invalid content type", importURL, "service-token", "text/plain", `{}`, 400, "INVALID_REQUEST"},
				{"malformed content type", importURL, "service-token", "application/json; charset", `{}`, 400, "INVALID_REQUEST"},
				{"missing namespace", "/api/v1/flow/import/orders/parent", "service-token", "application/json", `{}`, 400, "INVALID_REQUEST"},
				{"duplicate namespace", importURL + "&namespace=other", "service-token", "application/json", `{}`, 400, "INVALID_REQUEST"},
				{"invalid namespace", "/api/v1/flow/import/orders/parent?namespace=../prod", "service-token", "application/json", `{}`, 400, "INVALID_REQUEST"},
				{"encoded slash", "/api/v1/flow/import/a%2Fb/parent?namespace=dev", "service-token", "application/json", `{}`, 400, "INVALID_REQUEST"},
				{"encoded backslash", "/api/v1/flow/import/orders/a%5Cb?namespace=dev", "service-token", "application/json", `{}`, 400, "INVALID_REQUEST"},
				{"reserved segment", "/api/v1/flow/import/%2e%2e/parent?namespace=dev", "service-token", "application/json", `{}`, 400, "INVALID_REQUEST"},
				{"missing flow", "/api/v1/flow/import/orders/?namespace=dev", "service-token", "application/json", `{}`, 400, "INVALID_REQUEST"},
				{"one path segment", "/api/v1/flow/import/orders?namespace=dev", "service-token", "application/json", `{}`, 400, "INVALID_REQUEST"},
				{"three path segments", "/api/v1/flow/import/orders/sub/parent?namespace=dev", "service-token", "application/json", `{}`, 400, "INVALID_REQUEST"},
				{"extension included", "/api/v1/flow/import/orders/parent.json?namespace=dev", "service-token", "application/json", `{}`, 400, "INVALID_REQUEST"},
				{"invalid JSON", importURL, "service-token", "application/json", `{`, 400, "INVALID_FLOW_FILE"},
				{"array", importURL, "service-token", "application/json", `[]`, 400, "INVALID_FLOW_FILE"},
				{"null", importURL, "service-token", "application/json", `null`, 400, "INVALID_FLOW_FILE"},
				{"trailing JSON", importURL, "service-token", "application/json", `{}{}`, 400, "INVALID_FLOW_FILE"},
				{"invalid UTF-8", importURL, "service-token", "application/json", `{"name":"` + "\xff" + `"}`, 400, "INVALID_FLOW_FILE"},
			}
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					assertImportError(t, callImport(t, f.app(t, nil), tt.target, tt.token, tt.media, tt.body), tt.status, tt.code, nil)
				})
			}
		})
	}
}

func TestImportRejectsFlowNamesContainingJSON(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			for _, name := range []string{"orders.json", "orders.json.to.csv", "orders%2Ejson.to.csv"} {
				t.Run(name, func(t *testing.T) {
					target := "/api/v1/flow/import/orders/" + name + "?namespace=dev"
					message := assertImportError(t, callImport(t, f.app(t, nil), target, "service-token", "application/json", `{}`), 400, "INVALID_REQUEST", nil)
					const want = "Specify one path segment each for bucketName and flowName. Remove .json from flowName."
					if message != want {
						t.Errorf("import error message = %q, want %q", message, want)
					}
				})
			}
		})
	}
}

func TestImportProviderErrorsStopFurtherCalls(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			tests := []struct {
				name       string
				status     int
				headers    map[string]string
				body       string
				wantStatus int
				code       string
			}{
				{"Git token rejected", 401, nil, `{"message":"Unauthorized"}`, 502, "PROVIDER_AUTHENTICATION_FAILED"},
				{"permission denied", 403, nil, `{"message":"Forbidden"}`, 403, "IMPORT_FORBIDDEN"},
				{"primary rate limit", 403, map[string]string{"X-RateLimit-Remaining": "0"}, `{"message":"Forbidden"}`, 502, "PROVIDER_ERROR"},
				{"secondary rate limit", 403, map[string]string{"Retry-After": "60"}, `{"message":"Forbidden"}`, 502, "PROVIDER_ERROR"},
				{"429 rate limit", 429, nil, `{"message":"Too Many Requests"}`, 502, "PROVIDER_ERROR"},
				{"provider unavailable", 503, nil, `{"message":"Unavailable"}`, 502, "PROVIDER_ERROR"},
			}
			for _, tt := range tests {
				t.Run(tt.name, func(t *testing.T) {
					step := f.repositoryStep(f.repository, tt.status)
					step.headers, step.body = tt.headers, tt.body
					assertImportError(t, performImport(t, f.app(t, []importStep{step}), `{}`), tt.wantStatus, tt.code, nil)
				})
			}
			t.Run("rate limited write cannot be confirmed", func(t *testing.T) {
				steps := append(f.begin(), f.parent(importHead, "", "")...)
				write := f.write(`{}`, false, 429)
				steps = append(steps, f.head(importHead), write)
				assertImportError(t, performImport(t, f.app(t, steps), `{}`), 502, "PROVIDER_ERROR", nil)
			})
		})
	}
}

func TestImportHandlesConcurrentAndUnconfirmedWrites(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			const body = `{"flow":"ready"}`
			t.Run("another writer commits matching flow before our write", func(t *testing.T) {
				steps := append(f.begin(), f.parent(importHead, "", "")...)
				steps = append(steps, f.head(importNext), f.ancestor(importHead, importNext, true))
				steps = append(steps, f.parent(importNext, body, "blob")...)
				steps = append(steps, f.parentVersion(importNext, importNext)...)
				steps = append(steps, f.head(importNext))
				f.assertSuccess(t, performImport(t, f.app(t, steps), body), importNext, false)
			})
			t.Run("rejected update after concurrent change", func(t *testing.T) {
				steps := append(f.begin(), f.parent(importHead, `{"flow":"old"}`, "blob")...)
				write := f.update(body, `{"flow":"old"}`, importHead, 409)
				if f.provider == "gitlab" {
					write.status = 400
				}
				write.body = `{"message":"The branch was updated"}`
				steps = append(steps, f.head(importHead), write, f.head(importNext), f.ancestor(importHead, importNext, true))
				steps = append(steps, f.parent(importNext, `{"flow":"concurrent"}`, "blob")...)
				steps = append(steps, f.parent(importNext, `{"flow":"concurrent"}`, "blob")...)
				write = f.update(body, `{"flow":"concurrent"}`, importNext, 201)
				write.body = f.commitResponse(write.writeJSON, importChild, importNext)
				steps = append(steps, f.head(importNext), write, f.head(importChild))
				f.assertSuccess(t, performImport(t, f.app(t, steps), body), importChild, true)
			})
			t.Run("unconfirmed write with matching content", func(t *testing.T) {
				steps := append(f.begin(), f.parent(importHead, "", "")...)
				write := f.write(body, false, 502)
				steps = append(steps, f.head(importHead), write, f.head(importChild), f.ancestor(importHead, importChild, true))
				steps = append(steps, f.read(f.repository, importChild, "orders", "parent", body, importNext, "blob")...)
				steps = append(steps, f.parentVersion(importChild, importNext)...)
				steps = append(steps, f.head(importChild))
				f.assertSuccess(t, performImport(t, f.app(t, steps), body), importNext, false)
			})
			t.Run("unconfirmed write without matching content", func(t *testing.T) {
				steps := append(f.begin(), f.parent(importHead, "", "")...)
				write := f.write(body, false, 502)
				steps = append(steps, f.head(importHead), write, f.head(importNext), f.ancestor(importHead, importNext, true))
				steps = append(steps, f.parent(importNext, `{"flow":"different"}`, "blob")...)
				assertImportError(t, performImport(t, f.app(t, steps), body), 502, "PROVIDER_ERROR", nil)
			})
		})
	}
}

func TestImportReusesParentWhenChildCommitIsUnchanged(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			original := fmt.Sprintf(`{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"one","branch":"nifi-dev","version":%q}}`, importHead)
			stored := fmt.Sprintf(`{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"one","branch":"nifi-dev","version":%q}}`, importChild)
			steps := []importStep{f.repositoryStep(f.repository, 200), f.head(importNext)}
			steps = append(steps, f.childRead(f.repository, importNext, "shared", "one", `{"child":1}`, importChild, "blob")...)
			steps = append(steps, f.fileVersion(importNext, "shared", "one", importChild)...)
			steps = append(steps, f.parent(importNext, stored, "blob")...)
			steps = append(steps, f.parentVersion(importNext, importNext)...)
			steps = append(steps, f.head(importNext))
			f.assertSuccess(t, performImport(t, f.app(t, steps), original), importNext, false)
		})
	}
}

func TestImportAcceptsEncodedPathSegments(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			steps := append(f.begin(), f.read(f.repository, importHead, "sales ops", "day+end", `{}`, importHead, "blob")...)
			steps = append(steps, f.fileVersion(importHead, "sales ops", "day+end", importHead)...)
			steps = append(steps, f.head(importHead))
			app := f.app(t, steps)
			response := callImport(t, app, "/api/v1/flow/import/sales%20ops/day%2Bend?namespace=dev", "service-token", "application/json", "{}")
			want := entity.FlowImportResponse{Provider: f.provider, Repository: f.repository, BranchName: "nifi-dev", CommitSHA: importHead, Path: "nifi/versioned-flows/sales ops/day+end.json"}
			var got entity.FlowImportResponse
			if err := json.NewDecoder(response.Body).Decode(&got); err != nil || response.StatusCode != 200 || got != want {
				t.Errorf("encoded path import = %d, %+v, %v; want 200, %+v", response.StatusCode, got, err, want)
			}
		})
	}
}

func TestImportRejectsInvalidChildCoordinateBeforeGitCalls(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			for _, tt := range []struct{ name, body string }{
				{"invalid coordinates type", `{"versionedFlowCoordinates":[]}`},
				{"missing flow ID", `{"versionedFlowCoordinates":{"bucketId":"shared"}}`},
				{"flow ID includes extension", `{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"child.json"}}`},
				{"flow ID contains embedded JSON substring", `{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"child.json.v2"}}`},
				{"path traversal", `{"versionedFlowCoordinates":{"bucketId":"../shared","flowId":"child"}}`},
				{"invalid branch", `{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"child","branch":"refs/heads/main"}}`},
				{"invalid storageLocation type", `{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"child","storageLocation":{},"branch":"main"}}`},
			} {
				t.Run(tt.name, func(t *testing.T) {
					assertImportError(t, performImport(t, f.app(t, nil), tt.body), 400, "INVALID_REQUEST", nil)
				})
			}
		})
	}
}

func TestImportLargeFlowCanBeWritten(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			const prefix = `{"flowContents":"`
			const suffix = `"}`
			body := prefix + strings.Repeat("<", entity.MaxFlowSize-len(prefix)-len(suffix)) + suffix
			steps := append(f.begin(), f.parent(importHead, "", "")...)
			write := f.write(body, false, 201)
			write.writeSize = len(write.writeJSON)
			steps = append(steps, f.head(importHead), write, f.head(importNext))
			steps = append(steps, f.repositoryStep(f.repository, 200), f.head(importNext))
			steps = append(steps, f.parent(importNext, write.writeJSON, "blob")...)
			steps = append(steps, f.parentVersion(importNext, importNext)...)
			steps = append(steps, f.head(importNext))
			app := f.app(t, steps)
			f.assertSuccess(t, performImport(t, app, body), importNext, true)
			f.assertSuccess(t, performImport(t, app, body), importNext, false)
		})
	}
}

func TestImportRateLimitOnWriteConfirmationStopsFurtherCalls(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			steps := append(f.begin(), f.parent(importHead, "", "")...)
			write := f.write(`{}`, false, 502)
			throttled := f.head(importNext)
			throttled.status = 403
			throttled.headers = map[string]string{"Retry-After": "120"}
			steps = append(steps, f.head(importHead), write, throttled)
			assertImportError(t, performImport(t, f.app(t, steps), `{}`), 502, "PROVIDER_ERROR", nil)
		})
	}
}

func TestImportGitHubSecondaryRateLimitWithoutHeaders(t *testing.T) {
	f := importFixtures[0]
	steps := append(f.begin(), f.parent(importHead, "", "")...)
	write := f.write(`{}`, false, 403)
	write.body = `{"message":"You have exceeded a secondary rate limit."}`
	steps = append(steps, f.head(importHead), write)
	assertImportError(t, performImport(t, f.app(t, steps), `{}`), 502, "PROVIDER_ERROR", nil)
}

func TestImportAncestorPathConflict(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			steps := f.begin()
			reads := f.parent(importHead, "", "")
			reads[1].status = 404
			reads[1].body = `{"message":"Not Found"}`
			steps = append(steps, reads...)
			base := f.base(f.repository)
			if f.provider == "github" {
				rootTree := testTreeSHA(f.repository, importHead, "")
				steps = append(steps,
					importStep{method: "GET", path: base + "/git/commits/" + importHead, status: 200, body: fmt.Sprintf(`{"sha":%q,"tree":{"sha":%q}}`, importHead, rootTree)},
					importStep{method: "GET", path: base + "/git/trees/" + rootTree, status: 200, body: githubTreeEntry("nifi", "blob", "100644", importBlob)})
			} else {
				steps = append(steps, importStep{method: "GET", path: base + "/repository/tree", query: url.Values{"ref": {importHead}, "per_page": {"100"}, "page": {"1"}}, status: 200, body: gitlabTreeEntry("nifi", "nifi", "blob", "100644", importBlob)})
			}
			assertImportError(t, performImport(t, f.app(t, steps), `{}`), 409, "TARGET_PATH_CONFLICT", nil)
		})
	}
}

func TestImportProtectedBranchRejectsWrite(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			steps := append(f.begin(), f.parent(importHead, "", "")...)
			write := f.write(`{}`, false, 403)
			write.body = `{"message":"You are not allowed to push to this protected branch."}`
			steps = append(steps, f.head(importHead), write)
			assertImportError(t, performImport(t, f.app(t, steps), `{}`), 403, "IMPORT_FORBIDDEN", nil)
		})
	}
}

func TestImportOmitsExplicitSameRepositoryLocation(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			storage := "git@github.com:" + f.repository + ".git"
			if f.provider == "gitlab" {
				storage = "git@gitlab.example.com:" + f.repository + ".git"
			}
			coordinates := map[string]any{
				"bucketId": "shared", "flowId": "one", "branch": "nifi-dev", "version": importHead, "storageLocation": storage,
			}
			original := jsonText(map[string]any{"versionedFlowCoordinates": coordinates})
			coordinates["version"] = importChild
			delete(coordinates, "storageLocation")
			want := jsonText(map[string]any{"versionedFlowCoordinates": coordinates})
			steps := append(f.begin(), f.childRead(f.repository, importHead, "shared", "one", `{"child":1}`, importChild, "blob")...)
			steps = append(steps, f.fileVersion(importHead, "shared", "one", importChild)...)
			steps = append(steps, f.parent(importHead, "", "")...)
			steps = append(steps, f.head(importHead), f.write(want, false, 201), f.head(importNext))
			f.assertSuccess(t, performImport(t, f.app(t, steps), original), importNext, true)
		})
	}
}

func TestImportGitLabTreePagination(t *testing.T) {
	f := importFixtures[1]
	var entries []string
	for i := 0; i < 100; i++ {
		name := fmt.Sprintf("other-%03d.json", i)
		entry := gitlabTreeEntry("nifi/versioned-flows/orders/"+name, name, "blob", "100644", importBlob)
		entries = append(entries, strings.TrimSuffix(strings.TrimPrefix(entry, "["), "]"))
	}
	fullPage := "[" + strings.Join(entries, ",") + "]"
	t.Run("full final page", func(t *testing.T) {
		steps := append(f.begin(), f.parent(importHead, "", "")...)
		steps[len(steps)-1].body = fullPage
		steps[len(steps)-1].headers = map[string]string{"X-Next-Page": ""}
		steps = append(steps, f.head(importHead), f.write(`{}`, false, 201), f.head(importNext))
		f.assertSuccess(t, performImport(t, f.app(t, steps), `{}`), importNext, true)
	})
	t.Run("flow on next page", func(t *testing.T) {
		reads := f.parent(importHead, `{}`, "blob")
		pageTwo := reads[len(reads)-1]
		pageOne := pageTwo
		pageOne.body = fullPage
		pageOne.headers = map[string]string{"X-Next-Page": "2"}
		pageTwo.query = url.Values{"ref": {importHead}, "per_page": {"100"}, "page": {"2"}, "path": {"nifi/versioned-flows/orders"}}
		steps := append(f.begin(), reads[:len(reads)-1]...)
		steps = append(steps, pageOne, pageTwo, f.head(importHead))
		f.assertSuccess(t, performImport(t, f.app(t, steps), `{}`), importHead, false)
	})
}

func TestImportMissingGitHubParentCommitHistory(t *testing.T) {
	f := importFixtures[0]
	const body = `{"flow":"ready"}`
	t.Run("matching content", func(t *testing.T) {
		steps := append(f.begin(), f.parent(importHead, body, "blob")...)
		history := f.parentVersion(importHead, importHead)[0]
		history.body = "[]"
		steps = append(steps, history)
		assertImportError(t, performImport(t, f.app(t, steps), body), 502, "PROVIDER_ERROR", nil)
	})
	t.Run("unconfirmed write", func(t *testing.T) {
		steps := append(f.begin(), f.parent(importHead, "", "")...)
		steps = append(steps, f.head(importHead), f.write(body, false, 502), f.head(importNext), f.ancestor(importHead, importNext, true))
		steps = append(steps, f.parent(importNext, body, "blob")...)
		history := f.parentVersion(importNext, importNext)[0]
		history.body = "[]"
		steps = append(steps, history)
		assertImportError(t, performImport(t, f.app(t, steps), body), 502, "PROVIDER_ERROR", nil)
	})
}

func TestImportMissingGitHubChildCommitHistory(t *testing.T) {
	f := importFixtures[0]
	reference := map[string]any{"bucketId": "shared", "flowId": "child", "branch": "nifi-dev", "version": importChild}
	steps := append(f.begin(), f.childRead(f.repository, importHead, "shared", "child", `{}`, importChild, "blob")...)
	history := f.fileVersion(importHead, "shared", "child", importChild)[0]
	history.body = "[]"
	steps = append(steps, history)
	message := assertImportError(t, performImport(t, f.app(t, steps), jsonText(map[string]any{"versionedFlowCoordinates": reference})), 422, "CHILD_FLOW_VERSION_NOT_FOUND", reference)
	const want = "Could not find a commit for the referenced child flow on the target branch."
	if message != want {
		t.Errorf("error message = %q, want %q", message, want)
	}
}

func TestImportRejectsBodyExceedingLimit(t *testing.T) {
	const prefix = `{"flowContents":"`
	const suffix = `"}`
	body := prefix + strings.Repeat("x", entity.MaxFlowSize-len(prefix)-len(suffix)+1) + suffix
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			app := f.app(t, nil)
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- app.Listener(listener) }()
			t.Cleanup(func() {
				if err := app.Shutdown(); err != nil {
					t.Errorf("shutdown Fiber: %v", err)
				}
				if err := <-done; err != nil {
					t.Errorf("serve Fiber: %v", err)
				}
			})
			conn, err := net.Dial("tcp", listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if closeErr := conn.Close(); closeErr != nil {
					t.Errorf("close import connection: %v", closeErr)
				}
			}()
			if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			// A declared oversized body must be rejected before transmission.
			_, err = fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer service-token\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", importURL, listener.Addr(), len(body))
			if err != nil {
				t.Fatal(err)
			}
			response, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if closeErr := response.Body.Close(); closeErr != nil {
					t.Errorf("close import response body: %v", closeErr)
				}
			}()
			assertImportError(t, response, http.StatusRequestEntityTooLarge, "FLOW_FILE_LIMIT_EXCEEDED", nil)
			if got := response.Header.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
				t.Errorf("oversized import Content-Type = %q, want application/json", got)
			}
		})
	}
}

func testBlobSHA(content string) string {
	return fmt.Sprintf("%x", sha1.Sum([]byte(fmt.Sprintf("blob %d\x00%s", len(content), content))))
}

func testTreeSHA(repository, ref, path string) string {
	return fmt.Sprintf("%x", sha1.Sum([]byte(repository+"\x00"+ref+"\x00"+path)))
}

func (f importFixture) update(content, previousContent, previousCommit string, status int) importStep {
	step := f.write(content, true, status)
	step.previousBlob = testBlobSHA(previousContent)
	step.previousCommit = previousCommit
	return step
}

func TestImportMalformedWriteResponseRequiresConfirmation(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			const body = `{"flow":"ready"}`
			steps := append(f.begin(), f.parent(importHead, "", "")...)
			write := f.write(body, false, 201)
			write.body = strings.ReplaceAll(write.body, importNext, "2222222")
			steps = append(steps, f.head(importHead), write, f.head(importNext), f.ancestor(importHead, importNext, true))
			steps = append(steps, f.parent(importNext, body, "blob")...)
			steps = append(steps, f.parentVersion(importNext, importNext)...)
			steps = append(steps, f.head(importNext))
			f.assertSuccess(t, performImport(t, f.app(t, steps), body), importNext, false)
		})
	}
}

func TestImportConflictingSymlink(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			reads := f.parent(importHead, `{}`, "blob")
			if f.provider == "github" {
				// The contents endpoint returns the target file's content when a symlink points to a file.
				reads[1].body = fmt.Sprintf(`{"type":"dir","entries":[{"type":"symlink","path":%q,"sha":%q}]}`, importPath, importBlob)
			} else {
				reads[1].body = gitlabTreeEntry(importPath, "parent.json", "blob", "120000", testBlobSHA(`{}`))
			}
			steps := append(f.begin(), reads...)
			assertImportError(t, performImport(t, f.app(t, steps), `{}`), 409, "TARGET_PATH_CONFLICT", nil)
		})
	}
}

func TestImportLargeChildUsesMetadataOnly(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			child := jsonText(map[string]any{"payload": strings.Repeat("x", 2<<20)})
			original := jsonText(map[string]any{"versionedFlowCoordinates": map[string]any{"bucketId": "shared", "flowId": "large", "branch": "nifi-source", "version": importHead}})
			want := jsonText(map[string]any{"versionedFlowCoordinates": map[string]any{"bucketId": "shared", "flowId": "large", "branch": "nifi-dev", "version": importChild}})
			steps := append(f.begin(), f.childRead(f.repository, importHead, "shared", "large", child, importChild, "blob")...)
			steps = append(steps, f.fileVersion(importHead, "shared", "large", importChild)...)
			steps = append(steps, f.parent(importHead, "", "")...)
			steps = append(steps, f.head(importHead), f.write(want, false, 201), f.head(importNext))
			f.assertSuccess(t, performImport(t, f.app(t, steps), original), importNext, true)
		})
	}
}

func TestImportLegacyGitLabEmptyDirectoryResponseChecksAncestorConflict(t *testing.T) {
	f := importFixtures[1]
	reads := f.parent(importHead, "", "")
	reads[1].body = "[]"
	steps := append(f.begin(), reads...)
	steps = append(steps, importStep{method: "GET", path: f.base(f.repository) + "/repository/tree",
		query: url.Values{"ref": {importHead}, "per_page": {"100"}, "page": {"1"}}, status: 200,
		body: gitlabTreeEntry("nifi", "nifi", "blob", "100644", importBlob)})
	assertImportError(t, performImport(t, f.app(t, steps), `{}`), 409, "TARGET_PATH_CONFLICT", nil)
}

func TestImportGitHubFullContentsListingFallsBackToTree(t *testing.T) {
	f := importFixtures[0]
	const content = `{}`
	reads := f.parent(importHead, content, "blob")
	entries := make([]map[string]string, 0, 1000)
	for i := 0; i < 1000; i++ {
		entries = append(entries, map[string]string{"type": "file", "path": fmt.Sprintf("nifi/versioned-flows/orders/other-%04d.json", i), "sha": importBlob})
	}
	reads[1].body = jsonText(map[string]any{"type": "dir", "entries": entries})
	steps := append(f.begin(), reads...)
	base := f.base(f.repository)
	rootTree := testTreeSHA(f.repository, importHead, "")
	nifiTree := testTreeSHA(f.repository, importHead, "nifi")
	flowTree := testTreeSHA(f.repository, importHead, "nifi/versioned-flows")
	bucketTree := testTreeSHA(f.repository, importHead, "nifi/versioned-flows/orders")
	steps = append(steps,
		importStep{method: "GET", path: base + "/git/commits/" + importHead, status: 200, body: fmt.Sprintf(`{"sha":%q,"tree":{"sha":%q}}`, importHead, rootTree)},
		importStep{method: "GET", path: base + "/git/trees/" + rootTree, status: 200, body: githubTreeEntry("nifi", "tree", "040000", nifiTree)},
		importStep{method: "GET", path: base + "/git/trees/" + nifiTree, status: 200, body: githubTreeEntry("versioned-flows", "tree", "040000", flowTree)},
		importStep{method: "GET", path: base + "/git/trees/" + flowTree, status: 200, body: githubTreeEntry("orders", "tree", "040000", bucketTree)},
		importStep{method: "GET", path: base + "/git/trees/" + bucketTree, status: 200, body: githubTreeEntry("parent.json", "blob", "100644", testBlobSHA(content))})
	steps = append(steps, f.parentVersion(importHead, importHead)...)
	steps = append(steps, f.head(importHead))
	f.assertSuccess(t, performImport(t, f.app(t, steps), content), importHead, false)
}

func TestImportCreatesFlowWhenDirectoryDoesNotExist(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			reads := f.parent(importHead, "", "")
			reads[1].status = 404
			reads[1].body = `{"message":"Not Found"}`
			steps := append(f.begin(), reads...)
			base := f.base(f.repository)
			if f.provider == "github" {
				rootTree := testTreeSHA(f.repository, importHead, "")
				steps = append(steps,
					importStep{method: "GET", path: base + "/git/commits/" + importHead, status: 200, body: fmt.Sprintf(`{"sha":%q,"tree":{"sha":%q}}`, importHead, rootTree)},
					importStep{method: "GET", path: base + "/git/trees/" + rootTree, status: 200, body: `{"tree":[],"truncated":false}`})
			} else {
				steps = append(steps, importStep{method: "GET", path: base + "/repository/tree", query: url.Values{"ref": {importHead}, "per_page": {"100"}, "page": {"1"}}, status: 200, body: "[]"})
			}
			steps = append(steps, f.head(importHead), f.write(`{}`, false, 201), f.head(importNext))
			f.assertSuccess(t, performImport(t, f.app(t, steps), `{}`), importNext, true)
		})
	}
}

func TestImportThrottledChildMetadataStopsFurtherCalls(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			for _, status := range []int{403, 429} {
				t.Run(fmt.Sprint(status), func(t *testing.T) {
					body := jsonText(map[string]any{"versionedFlowCoordinates": map[string]any{"bucketId": "shared", "flowId": "child", "branch": "nifi-source", "version": importChild}})
					metadata := f.childRead(f.repository, importHead, "shared", "child", `{}`, importChild, "blob")[0]
					metadata.status = status
					metadata.headers = map[string]string{"Retry-After": "60"}
					metadata.body = ""
					steps := append(f.begin(), metadata)
					assertImportError(t, performImport(t, f.app(t, steps), body), 502, "PROVIDER_ERROR", nil)
				})
			}
		})
	}
}

func gzipBody(t *testing.T, body string) []byte {
	t.Helper()
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return compressed.Bytes()
}

func callEncodedImport(t *testing.T, app *fiber.App, encoding string, body []byte) *http.Response {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, importURL, bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer service-token")
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Content-Encoding", encoding)
	response, err := app.Test(request, -1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := response.Body.Close(); closeErr != nil {
			t.Errorf("close import response body: %v", closeErr)
		}
	})
	return response
}

var compressedCodings = []struct {
	name   string
	encode func([]byte, []byte) []byte
}{
	{"gzip", fasthttp.AppendGzipBytes},
	{"deflate", fasthttp.AppendDeflateBytes},
	{"br", fasthttp.AppendBrotliBytes},
	{"zstd", fasthttp.AppendZstdBytes},
}

func TestImportAcceptsBoundedCompressedJSON(t *testing.T) {
	const body = `{"flowContents":{"name":"orders"}}`
	for _, coding := range compressedCodings {
		t.Run(coding.name, func(t *testing.T) {
			compressed := coding.encode(nil, []byte(body))
			for _, f := range importFixtures {
				t.Run(f.provider, func(t *testing.T) {
					steps := append(f.begin(), f.parent(importHead, "", "")...)
					steps = append(steps, f.head(importHead), f.write(body, false, 201), f.head(importNext))
					f.assertSuccess(t, callEncodedImport(t, f.app(t, steps), coding.name, compressed), importNext, true)
				})
			}
		})
	}
	t.Run("identity", func(t *testing.T) {
		f := importFixtures[0]
		steps := append(f.begin(), f.parent(importHead, "", "")...)
		steps = append(steps, f.head(importHead), f.write(body, false, 201), f.head(importNext))
		f.assertSuccess(t, callEncodedImport(t, f.app(t, steps), "identity", []byte(body)), importNext, true)
	})
}

func TestImportRejectsCompressedBodyExceedingLimit(t *testing.T) {
	const prefix = `{"flowContents":"`
	const suffix = `"}`
	body := []byte(prefix + strings.Repeat("x", entity.MaxFlowSize-len(prefix)-len(suffix)+1) + suffix)
	for _, coding := range compressedCodings {
		t.Run(coding.name, func(t *testing.T) {
			compressed := coding.encode(nil, body)
			if len(compressed) >= entity.MaxFlowSize {
				t.Fatalf("compressed input size = %d, want less than %d", len(compressed), entity.MaxFlowSize)
			}
			for _, f := range importFixtures {
				t.Run(f.provider, func(t *testing.T) {
					assertImportError(t, callEncodedImport(t, f.app(t, nil), coding.name, compressed), 413, "FLOW_FILE_LIMIT_EXCEEDED", nil)
				})
			}
		})
	}
}

func TestImportRejectsInvalidContentEncodings(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			t.Run("unsupported coding", func(t *testing.T) {
				assertImportError(t, callEncodedImport(t, f.app(t, nil), "unsupported", []byte(`{}`)), 400, "INVALID_REQUEST", nil)
			})
			t.Run("malformed gzip", func(t *testing.T) {
				assertImportError(t, callEncodedImport(t, f.app(t, nil), "gzip", []byte(`{}`)), 400, "INVALID_FLOW_FILE", nil)
			})
		})
	}
}

func TestImportNullChildReferenceRequiresNoChildLookup(t *testing.T) {
	const body = `{"processGroups":[{"versionedFlowCoordinates":null}]}`
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			steps := append(f.begin(), f.parent(importHead, "", "")...)
			steps = append(steps, f.head(importHead), f.write(body, false, 201), f.head(importNext))
			f.assertSuccess(t, performImport(t, f.app(t, steps), body), importNext, true)
		})
	}
}

func TestImportRepeatedChildReferenceUsesSingleLookup(t *testing.T) {
	const childPathBucket = "shared"
	const childPathFlow = "one"
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			first := map[string]any{"bucketId": childPathBucket, "flowId": childPathFlow, "branch": "nifi-source", "version": importHead}
			second := map[string]any{"bucketId": childPathBucket, "flowId": childPathFlow, "branch": "different-source", "version": importChildTwo, "storageLocation": f.storage}
			body := func() string {
				return jsonText(map[string]any{"processGroups": []any{map[string]any{"versionedFlowCoordinates": first}, map[string]any{"versionedFlowCoordinates": second}}})
			}
			original := body()
			first["branch"], first["version"] = "nifi-dev", importChild
			second["branch"], second["version"] = "nifi-dev", importChild
			delete(second, "storageLocation")
			want := body()
			steps := append(f.begin(), f.childRead(f.repository, importHead, childPathBucket, childPathFlow, `{"child":1}`, importChild, "blob")...)
			steps = append(steps, f.fileVersion(importHead, childPathBucket, childPathFlow, importChild)...)
			steps = append(steps, f.parent(importHead, "", "")...)
			steps = append(steps, f.head(importHead), f.write(want, false, 201), f.head(importNext))
			f.assertSuccess(t, performImport(t, f.app(t, steps), original), importNext, true)
		})
	}
}

func TestImportRechecksChildAfterConcurrentBranchChange(t *testing.T) {
	const finalSHA = "5555555555555555555555555555555555555555"
	original := fmt.Sprintf(`{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"one","branch":"nifi-source","version":%q}}`, importHead)
	want := fmt.Sprintf(`{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"one","branch":"nifi-dev","version":%q}}`, importChildTwo)
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			steps := append(f.begin(), f.childRead(f.repository, importHead, "shared", "one", `{"child":1}`, importChild, "blob")...)
			steps = append(steps, f.fileVersion(importHead, "shared", "one", importChild)...)
			steps = append(steps, f.parent(importHead, "", "")...)
			steps = append(steps, f.head(importNext), f.ancestor(importHead, importNext, true))
			steps = append(steps, f.childRead(f.repository, importNext, "shared", "one", `{"child":2}`, importChildTwo, "blob")...)
			steps = append(steps, f.fileVersion(importNext, "shared", "one", importChildTwo)...)
			steps = append(steps, f.parent(importNext, "", "")...)
			write := f.write(want, false, 201)
			write.body = f.commitResponse(write.writeJSON, finalSHA, importNext)
			steps = append(steps, f.head(importNext), write, f.head(finalSHA))
			f.assertSuccess(t, performImport(t, f.app(t, steps), original), finalSHA, true)
		})
	}
}

func TestImportRejectsMissingOrInvalidGitLabChildCommitMetadata(t *testing.T) {
	f := importFixtures[1]
	const body = `{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"one","branch":"nifi-dev"}}`
	for _, tt := range []struct{ name, value string }{
		{"missing header", ""},
		{"short SHA", "12345"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			metadata := f.childRead(f.repository, importHead, "shared", "one", `{}`, importChild, "blob")[0]
			if tt.value == "" {
				delete(metadata.headers, "X-Gitlab-Last-Commit-Id")
			} else {
				metadata.headers["X-Gitlab-Last-Commit-Id"] = tt.value
			}
			steps := append(f.begin(), metadata)
			assertImportError(t, performImport(t, f.app(t, steps), body), 502, "PROVIDER_ERROR", nil)
		})
	}
}

func TestImportRejectsRewrittenSnapshotBeforeWrite(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			steps := append(f.begin(), f.parent(importHead, "", "")...)
			steps = append(steps, f.head(importNext), f.ancestor(importHead, importNext, false))
			assertImportError(t, performImport(t, f.app(t, steps), `{}`), 409, "TARGET_BRANCH_CHANGED", nil)
		})
	}
}

func TestImportChecksSnapshotWhenBranchChangesDuringWrite(t *testing.T) {
	const finalSHA = "5555555555555555555555555555555555555555"
	original := fmt.Sprintf(`{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"one","branch":"nifi-source","version":%q}}`, importHead)
	want := fmt.Sprintf(`{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"one","branch":"nifi-dev","version":%q}}`, importChild)
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			stepsForWrite := func() []importStep {
				steps := append(f.begin(), f.childRead(f.repository, importHead, "shared", "one", `{"child":1}`, importChild, "blob")...)
				steps = append(steps, f.fileVersion(importHead, "shared", "one", importChild)...)
				steps = append(steps, f.parent(importHead, "", "")...)
				write := f.write(want, false, 201)
				write.body = f.commitResponse(write.writeJSON, finalSHA, importNext)
				return append(steps, f.head(importHead), write)
			}
			t.Run("snapshot remains reachable after another commit", func(t *testing.T) {
				steps := append(stepsForWrite(), f.ancestor(importHead, finalSHA, true), f.head(finalSHA))
				f.assertSuccess(t, performImport(t, f.app(t, steps), original), finalSHA, true)
			})
			t.Run("snapshot lost in branch rewrite", func(t *testing.T) {
				steps := append(stepsForWrite(), f.ancestor(importHead, finalSHA, false))
				assertImportError(t, performImport(t, f.app(t, steps), original), 409, "TARGET_BRANCH_CHANGED", nil)
			})
			t.Run("snapshot no longer exists", func(t *testing.T) {
				compare := f.ancestor(importHead, finalSHA, false)
				compare.status = 404
				compare.body = `{"message":"Not Found"}`
				steps := append(stepsForWrite(), compare)
				assertImportError(t, performImport(t, f.app(t, steps), original), 409, "TARGET_BRANCH_CHANGED", nil)
			})
		})
	}
}

func TestImportVerifiesCreatedCommitStillExistsInBranch(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			t.Run("branch advanced after successful write", func(t *testing.T) {
				steps := append(f.begin(), f.parent(importHead, "", "")...)
				steps = append(steps, f.head(importHead), f.write(`{}`, false, 201), f.head(importChild), f.ancestor(importNext, importChild, true))
				f.assertSuccess(t, performImport(t, f.app(t, steps), `{}`), importNext, true)
			})
			t.Run("created commit removed by branch rewrite", func(t *testing.T) {
				steps := append(f.begin(), f.parent(importHead, "", "")...)
				steps = append(steps, f.head(importHead), f.write(`{}`, false, 201), f.head(importChild), f.ancestor(importNext, importChild, false))
				assertImportError(t, performImport(t, f.app(t, steps), `{}`), 409, "TARGET_BRANCH_CHANGED", nil)
			})
			t.Run("target branch deleted after write", func(t *testing.T) {
				steps := append(f.begin(), f.parent(importHead, "", "")...)
				missing := f.branchStep(f.repository, importTarget, "", 404)
				steps = append(steps, f.head(importHead), f.write(`{}`, false, 201), missing)
				assertImportError(t, performImport(t, f.app(t, steps), `{}`), 409, "TARGET_BRANCH_CHANGED", nil)
			})
		})
	}
}

func TestImportNoOpRequiresReachableSnapshot(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			t.Run("snapshot remains reachable", func(t *testing.T) {
				steps := append(f.begin(), f.parent(importHead, `{}`, "blob")...)
				steps = append(steps, f.parentVersion(importHead, importHead)...)
				steps = append(steps, f.head(importNext), f.ancestor(importHead, importNext, true))
				f.assertSuccess(t, performImport(t, f.app(t, steps), `{}`), importHead, false)
			})
			t.Run("snapshot no longer reachable", func(t *testing.T) {
				steps := append(f.begin(), f.parent(importHead, `{}`, "blob")...)
				steps = append(steps, f.parentVersion(importHead, importHead)...)
				steps = append(steps, f.head(importNext), f.ancestor(importHead, importNext, false))
				assertImportError(t, performImport(t, f.app(t, steps), `{}`), 409, "TARGET_BRANCH_CHANGED", nil)
			})
		})
	}
}

func TestImportUnconfirmedWriteRejectsRewrittenSnapshot(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			steps := append(f.begin(), f.parent(importHead, "", "")...)
			steps = append(steps, f.head(importHead), f.write(`{}`, false, 502), f.head(importNext), f.ancestor(importHead, importNext, false))
			assertImportError(t, performImport(t, f.app(t, steps), `{}`), 409, "TARGET_BRANCH_CHANGED", nil)
		})
	}
}

func TestImportUnconfirmedWriteRequiresReachableSnapshot(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			matchingWrite := func() []importStep {
				steps := append(f.begin(), f.parent(importHead, "", "")...)
				steps = append(steps, f.head(importHead), f.write(`{}`, false, 502), f.head(importNext), f.ancestor(importHead, importNext, true))
				steps = append(steps, f.parent(importNext, `{}`, "blob")...)
				return append(steps, f.parentVersion(importNext, importNext)...)
			}
			t.Run("branch deleted after matching file lookup", func(t *testing.T) {
				steps := append(matchingWrite(), f.branchStep(f.repository, importTarget, "", 404))
				assertImportError(t, performImport(t, f.app(t, steps), `{}`), 409, "TARGET_BRANCH_CHANGED", nil)
			})
			t.Run("snapshot removed by branch rewrite", func(t *testing.T) {
				steps := append(matchingWrite(), f.head(importChild), f.ancestor(importNext, importChild, false))
				assertImportError(t, performImport(t, f.app(t, steps), `{}`), 409, "TARGET_BRANCH_CHANGED", nil)
			})
			t.Run("snapshot remains reachable after branch advance", func(t *testing.T) {
				steps := append(matchingWrite(), f.head(importChild), f.ancestor(importNext, importChild, true))
				f.assertSuccess(t, performImport(t, f.app(t, steps), `{}`), importNext, false)
			})
		})
	}
}

func TestImportThrottledAncestryCheckStopsFurtherCalls(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			steps := append(f.begin(), f.parent(importHead, "", "")...)
			compare := f.ancestor(importHead, importNext, true)
			compare.status = 429
			steps = append(steps, f.head(importNext), compare)
			assertImportError(t, performImport(t, f.app(t, steps), `{}`), 502, "PROVIDER_ERROR", nil)
		})
	}
}

func TestImportRetainsVerifiedSnapshotAcrossRetries(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			stepsForRetry := func() []importStep {
				steps := append(f.begin(), f.parent(importHead, "", "")...)
				steps = append(steps, f.head(importNext), f.ancestor(importHead, importNext, true))
				return append(steps, f.parent(importNext, "", "")...)
			}
			t.Run("history rewritten during retry", func(t *testing.T) {
				steps := append(stepsForRetry(), f.head(importChild), f.ancestor(importNext, importChild, false))
				assertImportError(t, performImport(t, f.app(t, steps), `{}`), 409, "TARGET_BRANCH_CHANGED", nil)
			})
			t.Run("branch deleted during retry", func(t *testing.T) {
				steps := append(stepsForRetry(), f.branchStep(f.repository, importTarget, "", 404))
				assertImportError(t, performImport(t, f.app(t, steps), `{}`), 409, "TARGET_BRANCH_CHANGED", nil)
			})
			t.Run("retry limit reached", func(t *testing.T) {
				steps := append(stepsForRetry(), f.head(importChild), f.ancestor(importNext, importChild, true))
				steps = append(steps, f.parent(importChild, "", "")...)
				steps = append(steps, f.head(importChildTwo), f.ancestor(importChild, importChildTwo, true))
				assertImportError(t, performImport(t, f.app(t, steps), `{}`), 502, "PROVIDER_ERROR", nil)
			})
		})
	}
}

func TestImportIgnoresSnapshotMetadataOnlyChanges(t *testing.T) {
	const flow = `"flow":{"identifier":"source-id","name":"orders"},"flowContents":{"processors":[{"properties":{"Log Level":"info"}}]}`
	const storedFlow = `"flow":{"identifier":"parent","name":"orders"},"flowContents":{"processors":[{"properties":{"Log Level":"info"}}]}`
	cases := []struct {
		name, stored, incoming string
	}{
		{"metadata changes", `{` + storedFlow + `,"snapshotMetadata":{"flowIdentifier":"incorrect-existing-id","author":"old","timestamp":1}}`, `{` + flow + `,"snapshotMetadata":{"author":"new","timestamp":2,"comments":"new comment","version":3}}`},
		{"incoming metadata omitted", `{` + storedFlow + `,"snapshotMetadata":{"flowIdentifier":"parent","author":"old"}}`, `{` + flow + `}`},
		{"stored metadata omitted", `{` + storedFlow + `}`, `{` + flow + `,"snapshotMetadata":{"author":"new","timestamp":2}}`},
	}
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			for _, tt := range cases {
				t.Run(tt.name, func(t *testing.T) {
					steps := append(f.begin(), f.parent(importHead, tt.stored, "blob")...)
					steps = append(steps, f.parentVersion(importHead, importHead)...)
					steps = append(steps, f.head(importHead))
					f.assertSuccess(t, performImport(t, f.app(t, steps), tt.incoming), importHead, false)
				})
			}
		})
	}
}

func TestImportSetsMissingSnapshotFlowIdentifierOnCreate(t *testing.T) {
	const contents = `"flowContents":{"identifier":"process-group-id","processors":[{"properties":{"Log Level":"info"}}]}`
	cases := []struct {
		name, incoming, want string
	}{
		{
			"registry export clears flow ID",
			`{` + contents + `,"snapshotMetadata":{"author":"admin-user","timestamp":1781175345270,"version":1}}`,
			`{` + contents + `,"snapshotMetadata":{"flowIdentifier":"parent","author":"admin-user","timestamp":1781175345270}}`,
		},
		{
			"blank comments",
			`{` + contents + `,"snapshotMetadata":{"comments":" \t "}}`,
			`{` + contents + `,"snapshotMetadata":{"flowIdentifier":"parent"}}`,
		},
	}
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			for _, tt := range cases {
				t.Run(tt.name, func(t *testing.T) {
					steps := append(f.begin(), f.parent(importHead, "", "")...)
					steps = append(steps, f.head(importHead), f.writeExpected(tt.want, "Import NiFi flow "+importPath, false, 201), f.head(importNext))
					f.assertSuccess(t, performImport(t, f.app(t, steps), tt.incoming), importNext, true)
				})
			}
		})
	}
}

func TestImportNormalizesSnapshotMetadataOnContentChange(t *testing.T) {
	const stored = `{"flow":{"identifier":"wrong-destination-id","name":"Orders"},"flowContents":{"identifier":"group-id","processors":[{"identifier":"processor-id","properties":{"Log Level":"info"}}]},"snapshotMetadata":{"flowIdentifier":"wrong-destination-id","author":"old","timestamp":1}}`
	const incoming = `{"flow":{"identifier":"source-id","name":"Orders"},"flowContents":{"identifier":"group-id","processors":[{"identifier":"processor-id","properties":{"Log Level":"debug"}}]},"snapshotMetadata":{"flowIdentifier":"source-id","bucketIdentifier":"source-bucket","branch":"source-branch","version":12,"comments":"Update processor logging","author":"admin-user","timestamp":1781175345270,"extra":"preserved"}}`
	const want = `{"flow":{"identifier":"parent","name":"Orders"},"flowContents":{"identifier":"group-id","processors":[{"identifier":"processor-id","properties":{"Log Level":"debug"}}]},"snapshotMetadata":{"flowIdentifier":"parent","author":"admin-user","timestamp":1781175345270,"extra":"preserved"}}`
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			steps := append(f.begin(), f.parent(importHead, stored, "blob")...)
			write := f.writeExpected(want, "Update processor logging", true, 201)
			if f.provider == "github" {
				write.status = 200
			}
			write.previousBlob = testBlobSHA(stored)
			write.previousCommit = importHead
			steps = append(steps, f.head(importHead), write, f.head(importNext))
			steps = append(steps, f.repositoryStep(f.repository, 200), f.head(importNext))
			steps = append(steps, f.parent(importNext, want, "blob")...)
			steps = append(steps, f.parentVersion(importNext, importNext)...)
			steps = append(steps, f.head(importNext))
			app := f.app(t, steps)
			f.assertSuccess(t, performImport(t, app, incoming), importNext, true)
			f.assertSuccess(t, performImport(t, app, incoming), importNext, false)
		})
	}
}

func TestImportConfirmsWriteIgnoringSnapshotMetadata(t *testing.T) {
	const incoming = `{"flowContents":{"processors":[{"properties":{"Log Level":"debug"}}]},"snapshotMetadata":{"author":"importer","timestamp":1}}`
	const want = `{"flowContents":{"processors":[{"properties":{"Log Level":"debug"}}]},"snapshotMetadata":{"flowIdentifier":"parent","author":"importer","timestamp":1}}`
	const observed = `{"flowContents":{"processors":[{"properties":{"Log Level":"debug"}}]},"snapshotMetadata":{"flowIdentifier":"parent","author":"other-writer","timestamp":2}}`
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			steps := append(f.begin(), f.parent(importHead, "", "")...)
			write := f.writeExpected(want, "Import NiFi flow "+importPath, false, 502)
			steps = append(steps, f.head(importHead), write, f.head(importNext), f.ancestor(importHead, importNext, true))
			steps = append(steps, f.parent(importNext, observed, "blob")...)
			steps = append(steps, f.parentVersion(importNext, importNext)...)
			steps = append(steps, f.head(importNext))
			f.assertSuccess(t, performImport(t, f.app(t, steps), incoming), importNext, false)
		})
	}
}

func TestImportComparesNestedSnapshotMetadata(t *testing.T) {
	const stored = `{"flowContents":{"snapshotMetadata":{"name":"old"}},"snapshotMetadata":{"flowIdentifier":"parent"}}`
	const incoming = `{"flowContents":{"snapshotMetadata":{"name":"new"}},"snapshotMetadata":{"flowIdentifier":"parent"}}`
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			steps := append(f.begin(), f.parent(importHead, stored, "blob")...)
			write := f.writeExpected(incoming, "Import NiFi flow "+importPath, true, 201)
			if f.provider == "github" {
				write.status = 200
			}
			write.previousBlob = testBlobSHA(stored)
			write.previousCommit = importHead
			steps = append(steps, f.head(importHead), write, f.head(importNext))
			f.assertSuccess(t, performImport(t, f.app(t, steps), incoming), importNext, true)
		})
	}
}

func TestImportUsesDestinationFilenameForFlowIdentifiers(t *testing.T) {
	const flowName = "report v1.2"
	const filePath = "nifi/versioned-flows/orders/report v1.2.json"
	const incoming = `{"flow":{"identifier":"source"},"flowContents":{"identifier":"root-group"},"snapshotMetadata":{"flowIdentifier":"source"}}`
	const want = `{"flow":{"identifier":"report v1.2"},"flowContents":{"identifier":"root-group"},"snapshotMetadata":{"flowIdentifier":"report v1.2"}}`
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			steps := append(f.begin(), f.read(f.repository, importHead, "orders", flowName, "", "", "")...)
			write := f.writeExpected(want, "Import NiFi flow "+filePath, false, 201)
			write.writePath = filePath
			if f.provider == "github" {
				write.path = f.base(f.repository) + "/contents/nifi/versioned-flows/orders/report%20v1.2.json"
			}
			steps = append(steps, f.head(importHead), write, f.head(importNext))
			response := callImport(t, f.app(t, steps), "/api/v1/flow/import/orders/report%20v1.2?namespace=dev", "service-token", "application/json", incoming)
			var got entity.FlowImportResponse
			expected := entity.FlowImportResponse{Provider: f.provider, Repository: f.repository, BranchName: "nifi-dev", CommitSHA: importNext, CommitCreated: true, Path: filePath}
			if err := json.NewDecoder(response.Body).Decode(&got); err != nil || response.StatusCode != http.StatusOK || got != expected {
				t.Errorf("import = HTTP %d, %+v, %v; want HTTP 200, %+v", response.StatusCode, got, err, expected)
			}
		})
	}
}
