package controller

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/gitprovider"
	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/service"
	"github.com/gofiber/fiber/v2"
)

const sourceSHA = "8f2d9e5a42b1c6d30e7f4a982f1c53b8429d7e61"
const concurrentSHA = "2f6d2cc854d049fe950d6349edd8cadc43ca3ac2"

func TestBranchCreation(t *testing.T) {
	tests := []struct {
		name        string
		provider    string
		repository  string
		source      string
		readBase    string
		createPath  string
		createError int
		createBody  string
		wantStatus  int
		wantSHA     string
	}{
		{
			name: "github pins the source SHA", provider: "github", repository: "owner/repo", source: "main",
			readBase: "/repos/owner/repo/branches/", createPath: "/repos/owner/repo/git/refs",
			createBody: fmt.Sprintf(`{"object":{"sha":%q}}`, sourceSHA),
			wantStatus: http.StatusCreated, wantSHA: sourceSHA,
		},
		{
			name: "gitlab encodes a nested project path", provider: "gitlab", repository: "group/sub/repo", source: "master",
			readBase: "/projects/group%2Fsub%2Frepo/repository/branches/", createPath: "/projects/group%2Fsub%2Frepo/repository/branches",
			createBody: fmt.Sprintf(`{"commit":{"id":%q}}`, sourceSHA),
			wantStatus: http.StatusCreated, wantSHA: sourceSHA,
		},
		{
			name: "a racing request uses the observed tip", provider: "github", repository: "owner/repo", source: "main",
			readBase: "/repos/owner/repo/branches/", createPath: "/repos/owner/repo/git/refs",
			createError: http.StatusUnprocessableEntity, wantStatus: http.StatusOK, wantSHA: concurrentSHA,
		},
		{
			name: "an unconfirmed write is checked", provider: "gitlab", repository: "group/sub/repo", source: "master",
			readBase: "/projects/group%2Fsub%2Frepo/repository/branches/", createPath: "/projects/group%2Fsub%2Frepo/repository/branches",
			createError: http.StatusBadGateway, wantStatus: http.StatusOK, wantSHA: concurrentSHA,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := "nifi-orders-dev"
			var written atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("Authorization"); got != "Bearer git-token" {
					t.Errorf("provider Authorization = %q", got)
				}
				switch {
				case r.Method == http.MethodGet && r.URL.EscapedPath() == tt.readBase+target:
					if !written.Load() {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					writeProviderResponse(t, w, fmt.Sprintf(`{"commit":{"sha":%q,"id":%q}}`, tt.wantSHA, tt.wantSHA))
				case r.Method == http.MethodGet && r.URL.EscapedPath() == tt.readBase+tt.source:
					writeProviderResponse(t, w, fmt.Sprintf(`{"commit":{"sha":%q,"id":%q}}`, sourceSHA, sourceSHA))
				case r.Method == http.MethodPost && r.URL.EscapedPath() == tt.createPath:
					assertCreateBranchRequest(t, r, tt.provider, target)
					written.Store(true)
					if tt.createError != 0 {
						w.WriteHeader(tt.createError)
						return
					}
					w.WriteHeader(http.StatusCreated)
					writeProviderResponse(t, w, tt.createBody)
				default:
					t.Errorf("unexpected provider request: %s %s", r.Method, r.URL.EscapedPath())
					w.WriteHeader(http.StatusInternalServerError)
				}
			}))
			defer server.Close()
			var git service.GitProvider
			if tt.provider == "github" {
				git = gitprovider.NewGitHub(server.URL, "git-token")
			} else {
				git = gitprovider.NewGitLab(server.URL, "git-token")
			}
			branches := service.NewBranches(tt.provider, tt.repository, git)
			app := fiber.New()
			RegisterBranchRoutes(app, branches, "service-token")

			want := entity.BranchResponse{
				Provider: tt.provider, Repository: tt.repository, BranchName: target,
				CommitSHA: tt.wantSHA, BranchCreated: tt.wantStatus == http.StatusCreated,
			}
			response := callBranches(t, app, "service-token", `{"namespace":"orders-dev"}`)
			assertBranchResponse(t, response, tt.wantStatus, want)

			want.BranchCreated = false
			retry := callBranches(t, app, "service-token", `{"namespace":"orders-dev","sourceBranch":"unused"}`)
			assertBranchResponse(t, retry, http.StatusOK, want)
		})
	}
}

func assertCreateBranchRequest(t *testing.T, request *http.Request, provider, target string) {
	t.Helper()
	var body map[string]string
	if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
		t.Errorf("decode create body: %v", err)
		return
	}
	want := map[string]string{"ref": "refs/heads/" + target, "sha": sourceSHA}
	if provider == "gitlab" {
		want = map[string]string{"branch": target, "ref": sourceSHA}
	}
	for field, expected := range want {
		if got := body[field]; got != expected {
			t.Errorf("%s create request field %s = %q, want %q", provider, field, got, expected)
		}
	}
}

func assertBranchResponse(t *testing.T, response *http.Response, wantStatus int, want entity.BranchResponse) {
	t.Helper()
	var result entity.BranchResponse
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatalf("decode branch response: %v", err)
	}
	if response.StatusCode != wantStatus || result != want {
		t.Fatalf("got status %d, response %+v; want %d, %+v", response.StatusCode, result, wantStatus, want)
	}
}

func TestBranchRequestErrors(t *testing.T) {
	app := fiber.New()
	RegisterBranchRoutes(app, service.NewBranches("github", "owner/repo", nil), "service-token")
	for _, tt := range []struct {
		token string
		body  string
		want  apiError
	}{
		{"wrong-token", `{"namespace":"orders-dev"}`, unauthenticated},
		{"service-token", `{"namespace":"../orders"}`, invalidRequest},
		{"service-token", `{"namespace":"orders","sourceBranch":"refs/heads/main"}`, invalidRequest},
		{"service-token", `{"namespace":"orders"}{}`, invalidRequest},
	} {
		response := callBranches(t, app, tt.token, tt.body)
		var result apiError
		err := json.NewDecoder(response.Body).Decode(&result)
		if err != nil || response.StatusCode != tt.want.status || result.Code != tt.want.Code {
			t.Errorf("body %q yielded %d, %+v, %v; want %d, %s", tt.body, response.StatusCode, result, err, tt.want.status, tt.want.Code)
		}
	}
}

func TestBranchRequestRejectsRepositoryOverrideAndNullSourceBranch(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("invalid request reached the provider via %s %s", r.Method, r.URL.Path)
		writeProviderResponse(t, w, fmt.Sprintf(`{"commit":{"sha":%q}}`, sourceSHA))
	}))
	defer provider.Close()
	app := fiber.New()
	branches := service.NewBranches("github", "owner/repo", gitprovider.NewGitHub(provider.URL, "git-token"))
	RegisterBranchRoutes(app, branches, "service-token")

	for _, tt := range []struct {
		name string
		body string
	}{
		{"repository override", `{"namespace":"orders-dev","repository":"owner/other"}`},
		{"null repository", `{"namespace":"orders-dev","repository":null}`},
		{"null source branch", `{"namespace":"orders-dev","sourceBranch":null}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			response := callBranches(t, app, "service-token", tt.body)
			var result apiError
			err := json.NewDecoder(response.Body).Decode(&result)
			if err != nil || response.StatusCode != http.StatusBadRequest || result.Code != "INVALID_REQUEST" {
				t.Fatalf("got status %d, code %q, decode error %v; want 400 INVALID_REQUEST", response.StatusCode, result.Code, err)
			}
		})
	}
}

func TestBranchCreatedConcurrentlyDuringMissingSourceLookup(t *testing.T) {
	const repository = "owner/configured"
	const target = "nifi-orders-dev"
	const source = "missing-source"

	var targetCreated atomic.Bool
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+repository+"/branches/"+target:
			if !targetCreated.Load() {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			writeProviderResponse(t, w, fmt.Sprintf(`{"commit":{"sha":%q}}`, concurrentSHA))
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+repository+"/branches/"+source:
			targetCreated.Store(true)
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/"+repository:
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected provider request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer provider.Close()
	app := fiber.New()
	branches := service.NewBranches("github", repository, gitprovider.NewGitHub(provider.URL, "git-token"))
	RegisterBranchRoutes(app, branches, "service-token")

	body := fmt.Sprintf(`{"namespace":"orders-dev","sourceBranch":%q}`, source)
	response := callBranches(t, app, "service-token", body)
	var result entity.BranchResponse
	err := json.NewDecoder(response.Body).Decode(&result)
	want := entity.BranchResponse{
		Provider: "github", Repository: repository, BranchName: target, CommitSHA: concurrentSHA,
	}
	if err != nil || response.StatusCode != http.StatusOK || result != want {
		t.Fatalf("got status %d, response %+v, decode error %v; want 200, %+v", response.StatusCode, result, err, want)
	}
}

func TestBranchProviderErrors(t *testing.T) {
	for _, tt := range []struct {
		name        string
		source      bool
		repository  bool
		writeStatus int
		want        apiError
	}{
		{name: "missing repository", want: repositoryNotFound},
		{name: "missing source", repository: true, want: sourceNotFound},
		{name: "write forbidden", source: true, writeStatus: http.StatusForbidden, want: forbidden},
		{name: "write could not be confirmed", source: true, writeStatus: http.StatusBadGateway, want: providerError},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/git/refs":
					w.WriteHeader(tt.writeStatus)
				case tt.source && r.URL.Path == "/repos/owner/repo/branches/main":
					writeProviderResponse(t, w, fmt.Sprintf(`{"commit":{"sha":%q}}`, sourceSHA))
				case tt.repository && r.URL.Path == "/repos/owner/repo":
					w.WriteHeader(http.StatusOK)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()
			branches := service.NewBranches("github", "owner/repo", gitprovider.NewGitHub(server.URL, "git-token"))
			app := fiber.New()
			RegisterBranchRoutes(app, branches, "service-token")
			response := callBranches(t, app, "service-token", `{"namespace":"orders-dev"}`)
			var result apiError
			err := json.NewDecoder(response.Body).Decode(&result)
			if err != nil || response.StatusCode != tt.want.status || result.Code != tt.want.Code {
				t.Fatalf("got status %d, response %+v, error %v; want %d, %s", response.StatusCode, result, err, tt.want.status, tt.want.Code)
			}
		})
	}
}

func writeProviderResponse(t *testing.T, w http.ResponseWriter, body string) {
	t.Helper()
	if _, err := io.WriteString(w, body); err != nil {
		t.Errorf("write Git provider response: %v", err)
	}
}

func callBranches(t *testing.T, app *fiber.App, token, body string) *http.Response {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/branches", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	response, err := app.Test(request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := response.Body.Close(); err != nil {
			t.Errorf("close branch response body: %v", err)
		}
	})
	return response
}
