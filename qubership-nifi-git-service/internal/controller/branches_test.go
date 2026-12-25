package controller

import (
	"bytes"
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
const wantProviderErrorMessage = "The Git provider did not confirm the result."

func TestBranchCreation(t *testing.T) {
	const defaultRequestBody = `{"namespace":"orders-dev"}`
	tests := []struct {
		name          string
		provider      string
		repository    string
		sourceSegment string
		requestBody   string
		readBase      string
		createPath    string
		createError   int
		createBody    string
		wantStatus    int
		wantSHA       string
	}{
		{
			name: "github pins the source SHA", provider: "github", repository: "owner/repo", sourceSegment: "main", requestBody: defaultRequestBody,
			readBase: "/repos/owner/repo/branches/", createPath: "/repos/owner/repo/git/refs",
			createBody: fmt.Sprintf(`{"object":{"sha":%q}}`, sourceSHA),
			wantStatus: http.StatusCreated, wantSHA: sourceSHA,
		},
		{
			name: "gitlab encodes a nested project path", provider: "gitlab", repository: "group/sub/repo", sourceSegment: "master", requestBody: defaultRequestBody,
			readBase: "/projects/group%2Fsub%2Frepo/repository/branches/", createPath: "/projects/group%2Fsub%2Frepo/repository/branches",
			createBody: fmt.Sprintf(`{"commit":{"id":%q}}`, sourceSHA),
			wantStatus: http.StatusCreated, wantSHA: sourceSHA,
		},
		{
			name: "gitlab encodes a slash in the source branch", provider: "gitlab", repository: "group/sub/repo",
			sourceSegment: "release%2F2026.12", requestBody: `{"namespace":"orders-dev","sourceBranch":"release/2026.12"}`,
			readBase: "/projects/group%2Fsub%2Frepo/repository/branches/", createPath: "/projects/group%2Fsub%2Frepo/repository/branches",
			createBody: fmt.Sprintf(`{"commit":{"id":%q}}`, sourceSHA),
			wantStatus: http.StatusCreated, wantSHA: sourceSHA,
		},
		{
			name: "a racing request uses the observed tip", provider: "github", repository: "owner/repo", sourceSegment: "main", requestBody: defaultRequestBody,
			readBase: "/repos/owner/repo/branches/", createPath: "/repos/owner/repo/git/refs",
			createError: http.StatusUnprocessableEntity, wantStatus: http.StatusOK, wantSHA: concurrentSHA,
		},
		{
			name: "an unconfirmed write is checked", provider: "gitlab", repository: "group/sub/repo", sourceSegment: "master", requestBody: defaultRequestBody,
			readBase: "/projects/group%2Fsub%2Frepo/repository/branches/", createPath: "/projects/group%2Fsub%2Frepo/repository/branches",
			createError: http.StatusBadGateway, wantStatus: http.StatusOK, wantSHA: concurrentSHA,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := "nifi-orders-dev"
			commitSHAField := "sha"
			if tt.provider == "gitlab" {
				commitSHAField = "id"
			}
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
					writeProviderResponse(t, w, fmt.Sprintf(`{"commit":{%q:%q}}`, commitSHAField, tt.wantSHA))
				case r.Method == http.MethodGet && r.URL.EscapedPath() == tt.readBase+tt.sourceSegment:
					writeProviderResponse(t, w, fmt.Sprintf(`{"commit":{%q:%q}}`, commitSHAField, sourceSHA))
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
			response := callBranches(t, app, "service-token", tt.requestBody)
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
		token      string
		body       string
		wantStatus int
		wantCode   string
	}{
		{"wrong-token", `{"namespace":"orders-dev"}`, http.StatusUnauthorized, "UNAUTHENTICATED"},
		{"service-token", `{"namespace":"../orders"}`, http.StatusBadRequest, "INVALID_REQUEST"},
		{"service-token", `{"namespace":"orders","sourceBranch":"refs/heads/main"}`, http.StatusBadRequest, "INVALID_REQUEST"},
		{"service-token", `{"namespace":"orders"}{}`, http.StatusBadRequest, "INVALID_REQUEST"},
	} {
		response := callBranches(t, app, tt.token, tt.body)
		var result apiError
		err := json.NewDecoder(response.Body).Decode(&result)
		if err != nil || response.StatusCode != tt.wantStatus || result.Code != tt.wantCode {
			t.Errorf("body %q yielded %d, %+v, %v; want %d, %s", tt.body, response.StatusCode, result, err, tt.wantStatus, tt.wantCode)
		}
	}
}

func TestBranchRequestContentTypeErrors(t *testing.T) {
	const validBody = `{"namespace":"orders-dev"}`
	const contentTypeMessage = "Set the Content-Type header to application/json."
	app := fiber.New()
	RegisterBranchRoutes(app, service.NewBranches("github", "owner/repo", nil), "service-token")

	tests := []struct {
		name        string
		contentType string
		body        string
		wantMessage string
	}{
		{"wrong media type", "text/plain", validBody, contentTypeMessage},
		{"missing header", "", validBody, contentTypeMessage},
		{"malformed media type", "application/json; charset", validBody, contentTypeMessage},
		{"valid header with malformed JSON", "application/json; charset=utf-8", "{", "The request contains a missing or invalid field."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			response := callBranchesWithContentType(t, app, "service-token", tt.contentType, tt.body)
			assertAPIError(t, response, apiError{http.StatusBadRequest, "INVALID_REQUEST", tt.wantMessage})
		})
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
		wantStatus  int
		wantCode    string
	}{
		{name: "missing repository", wantStatus: http.StatusNotFound, wantCode: "REPOSITORY_NOT_FOUND"},
		{name: "missing source", repository: true, wantStatus: http.StatusNotFound, wantCode: "SOURCE_BRANCH_NOT_FOUND"},
		{name: "write forbidden", source: true, writeStatus: http.StatusForbidden, wantStatus: http.StatusForbidden, wantCode: "BRANCH_CREATION_FORBIDDEN"},
		{name: "write could not be confirmed", source: true, writeStatus: http.StatusBadGateway, wantStatus: http.StatusBadGateway, wantCode: "PROVIDER_ERROR"},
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
			if err != nil || response.StatusCode != tt.wantStatus || result.Code != tt.wantCode {
				t.Fatalf("got status %d, response %+v, error %v; want %d, %s", response.StatusCode, result, err, tt.wantStatus, tt.wantCode)
			}
		})
	}
}

func TestProviderAccessFailureIdentifiesOperation(t *testing.T) {
	type providerStep struct {
		method string
		path   string
		status int
		body   string
	}
	const targetPath = "/repos/owner/repo/branches/nifi-orders-dev"
	const sourcePath = "/repos/owner/repo/branches/main"
	const repositoryPath = "/repos/owner/repo"
	const createPath = "/repos/owner/repo/git/refs"
	const readingBranch = "reading the branch"

	targetMissing := providerStep{http.MethodGet, targetPath, http.StatusNotFound, ""}
	sourceMissing := providerStep{http.MethodGet, sourcePath, http.StatusNotFound, ""}
	sourceFound := providerStep{http.MethodGet, sourcePath, http.StatusOK, fmt.Sprintf(`{"commit":{"sha":%q}}`, sourceSHA)}
	repositoryFound := providerStep{http.MethodGet, repositoryPath, http.StatusOK, ""}
	writeFailed := providerStep{http.MethodPost, createPath, http.StatusBadGateway, ""}
	readForbidden := apiError{http.StatusForbidden, "PROVIDER_ACCESS_FORBIDDEN", "The Git provider denied access while reading the branch. Ask the service operator to check repository read permissions for GIT_TOKEN."}
	repositoryForbidden := apiError{http.StatusForbidden, "PROVIDER_ACCESS_FORBIDDEN", "The Git provider denied access while checking the repository. Ask the service operator to check repository read permissions for GIT_TOKEN."}
	writeForbidden := apiError{http.StatusForbidden, "BRANCH_CREATION_FORBIDDEN", "The configured Git credentials or repository rules forbid branch creation."}
	tests := []struct {
		name      string
		steps     []providerStep
		method    string
		path      string
		operation string
		want      apiError
	}{
		{"initial branch lookup", nil, http.MethodGet, targetPath, readingBranch, readForbidden},
		{"source branch lookup", []providerStep{targetMissing}, http.MethodGet, sourcePath, readingBranch, readForbidden},
		{"repository lookup", []providerStep{targetMissing, sourceMissing}, http.MethodGet, repositoryPath, "checking the repository", repositoryForbidden},
		{"branch creation", []providerStep{targetMissing, sourceFound}, http.MethodPost, createPath, "creating the branch", writeForbidden},
		{"branch confirmation after failed write", []providerStep{targetMissing, sourceFound, writeFailed}, http.MethodGet, targetPath, readingBranch, readForbidden},
		{"branch confirmation after missing source", []providerStep{targetMissing, sourceMissing, repositoryFound}, http.MethodGet, targetPath, readingBranch, readForbidden},
	}
	for _, tt := range tests {
		for _, failure := range []struct {
			name   string
			status int
			want   apiError
		}{
			{"authentication", http.StatusUnauthorized, apiError{
				status: http.StatusBadGateway,
				Code:   "PROVIDER_AUTHENTICATION_FAILED",
				Message: "The Git provider rejected the credentials while " + tt.operation +
					". Ask the service operator to check GIT_TOKEN.",
			}},
			{"permission", http.StatusForbidden, tt.want},
		} {
			t.Run(tt.name+"/"+failure.name, func(t *testing.T) {
				steps := append(append([]providerStep(nil), tt.steps...), providerStep{tt.method, tt.path, failure.status, ""})
				var calls atomic.Int32
				provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					index := int(calls.Add(1)) - 1
					if index >= len(steps) {
						t.Errorf("unexpected provider request: %s %s", r.Method, r.URL.Path)
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					step := steps[index]
					if r.Method != step.method || r.URL.Path != step.path {
						t.Errorf("provider request = %s %s, want %s %s", r.Method, r.URL.Path, step.method, step.path)
					}
					w.WriteHeader(step.status)
					writeProviderResponse(t, w, step.body)
				}))
				defer provider.Close()
				app := fiber.New()
				branches := service.NewBranches("github", "owner/repo", gitprovider.NewGitHub(provider.URL, "git-token"))
				RegisterBranchRoutes(app, branches, "service-token")

				response := callBranches(t, app, "service-token", `{"namespace":"orders-dev"}`)
				assertAPIError(t, response, failure.want)
				if got := int(calls.Load()); got != len(steps) {
					t.Errorf("provider calls = %d, want %d", got, len(steps))
				}
			})
		}
	}
}

func TestBranchCreationRuleViolationSkipsConfirmation(t *testing.T) {
	tests := []struct {
		name           string
		provider       string
		repository     string
		targetPath     string
		sourcePath     string
		sourceResponse string
		createPath     string
		createStatus   int
		createResponse string
	}{
		{
			name: "gitlab HTTP 400 protected branch", provider: "gitlab", repository: "group/sub/repo",
			targetPath:     "/projects/group%2Fsub%2Frepo/repository/branches/nifi-orders-dev",
			sourcePath:     "/projects/group%2Fsub%2Frepo/repository/branches/master",
			sourceResponse: fmt.Sprintf(`{"commit":{"id":%q}}`, sourceSHA),
			createPath:     "/projects/group%2Fsub%2Frepo/repository/branches",
			createStatus:   http.StatusBadRequest,
			createResponse: `{"message":"You are not allowed to create this protected branch."}`,
		},
		{
			name: "github HTTP 422 repository rule", provider: "github", repository: "owner/repo",
			targetPath:     "/repos/owner/repo/branches/nifi-orders-dev",
			sourcePath:     "/repos/owner/repo/branches/main",
			sourceResponse: fmt.Sprintf(`{"commit":{"sha":%q}}`, sourceSHA),
			createPath:     "/repos/owner/repo/git/refs",
			createStatus:   http.StatusUnprocessableEntity,
			createResponse: `{"message":"Repository rule violations found."}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			steps := []struct {
				method string
				path   string
				status int
				body   string
			}{
				{http.MethodGet, tt.targetPath, http.StatusNotFound, ""},
				{http.MethodGet, tt.sourcePath, http.StatusOK, tt.sourceResponse},
				{http.MethodPost, tt.createPath, tt.createStatus, tt.createResponse},
			}
			var calls atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				index := int(calls.Add(1)) - 1
				if index >= len(steps) {
					t.Errorf("unexpected request after branch creation was forbidden: %s %s", r.Method, r.URL.EscapedPath())
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				step := steps[index]
				if r.Method != step.method || r.URL.EscapedPath() != step.path {
					t.Errorf("provider request = %s %s, want %s %s", r.Method, r.URL.EscapedPath(), step.method, step.path)
				}
				w.WriteHeader(step.status)
				writeProviderResponse(t, w, step.body)
			}))
			defer provider.Close()

			var git service.GitProvider
			if tt.provider == "gitlab" {
				git = gitprovider.NewGitLab(provider.URL, "git-token")
			} else {
				git = gitprovider.NewGitHub(provider.URL, "git-token")
			}
			app := fiber.New()
			branches := service.NewBranches(tt.provider, tt.repository, git)
			RegisterBranchRoutes(app, branches, "service-token")

			response := callBranches(t, app, "service-token", `{"namespace":"orders-dev"}`)
			assertAPIError(t, response, apiError{
				status:  http.StatusForbidden,
				Code:    "BRANCH_CREATION_FORBIDDEN",
				Message: "The configured Git credentials or repository rules forbid branch creation.",
			})
			if got := int(calls.Load()); got != len(steps) {
				t.Errorf("provider calls = %d, want %d", got, len(steps))
			}
		})
	}
}

func TestGitHubBranchLookupRateLimit(t *testing.T) {
	tests := []struct {
		name      string
		remaining string
		message   string
		want      apiError
	}{
		{"secondary limit with primary quota left", "250", "You have exceeded a secondary rate limit.", apiError{http.StatusBadGateway, "PROVIDER_ERROR", wantProviderErrorMessage}},
		{"exhausted primary limit", "0", "Forbidden", apiError{http.StatusBadGateway, "PROVIDER_ERROR", wantProviderErrorMessage}},
		{"primary limit message with quota left", "250", "API rate limit exceeded.", apiError{http.StatusBadGateway, "PROVIDER_ERROR", wantProviderErrorMessage}},
		{"primary limit message without quota header", "", "API rate limit exceeded.", apiError{http.StatusBadGateway, "PROVIDER_ERROR", wantProviderErrorMessage}},
		{"permission denied with primary quota left", "250", "Resource not accessible by integration", apiError{http.StatusForbidden, "PROVIDER_ACCESS_FORBIDDEN", "The Git provider denied access while reading the branch. Ask the service operator to check repository read permissions for GIT_TOKEN."}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/repos/owner/repo/branches/nifi-orders-dev" {
					t.Errorf("unexpected provider request: %s %s", r.Method, r.URL.Path)
				}
				if tt.remaining != "" {
					w.Header().Set("X-RateLimit-Remaining", tt.remaining)
				}
				w.WriteHeader(http.StatusForbidden)
				writeProviderResponse(t, w, fmt.Sprintf(`{"message":%q}`, tt.message))
			}))
			defer provider.Close()
			app := fiber.New()
			branches := service.NewBranches("github", "owner/repo", gitprovider.NewGitHub(provider.URL, "git-token"))
			RegisterBranchRoutes(app, branches, "service-token")
			response := callBranches(t, app, "service-token", `{"namespace":"orders-dev"}`)
			assertAPIError(t, response, tt.want)
		})
	}
}

func TestRateLimitedMissingSourceConfirmation(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		retryAfter string
		message    string
	}{
		{"429 with Retry-After", http.StatusTooManyRequests, "120", ""},
		{"403 with secondary limit message", http.StatusForbidden, "", "You have exceeded a secondary rate limit."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var targetReads atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if targetReads.Load() >= 2 {
					t.Errorf("unexpected request after throttling: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/branches/nifi-orders-dev":
					if targetReads.Add(1) == 1 {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					if tt.retryAfter != "" {
						w.Header().Set("Retry-After", tt.retryAfter)
					}
					w.Header().Set("X-RateLimit-Remaining", "250")
					w.WriteHeader(tt.status)
					writeProviderResponse(t, w, fmt.Sprintf(`{"message":%q}`, tt.message))
				case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/branches/main":
					w.WriteHeader(http.StatusNotFound)
				case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo":
					w.WriteHeader(http.StatusOK)
				default:
					t.Errorf("unexpected provider request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
				}
			}))
			defer provider.Close()
			app := fiber.New()
			branches := service.NewBranches("github", "owner/repo", gitprovider.NewGitHub(provider.URL, "git-token"))
			RegisterBranchRoutes(app, branches, "service-token")

			response := callBranches(t, app, "service-token", `{"namespace":"orders-dev"}`)
			assertAPIError(t, response, apiError{http.StatusBadGateway, "PROVIDER_ERROR", wantProviderErrorMessage})
			if got := targetReads.Load(); got != 2 {
				t.Errorf("target branch reads = %d, want 2", got)
			}
		})
	}
}

func TestGitHubBranchCreationRateLimitSkipsConfirmation(t *testing.T) {
	tests := []struct {
		name       string
		status     int
		retryAfter string
		message    string
	}{
		{"429 with Retry-After", http.StatusTooManyRequests, "120", ""},
		{"429 without Retry-After", http.StatusTooManyRequests, "", ""},
		{"403 with Retry-After", http.StatusForbidden, "120", ""},
		{"403 with secondary limit message", http.StatusForbidden, "", "You have exceeded a secondary rate limit."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var throttled atomic.Bool
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if throttled.Load() {
					t.Errorf("unexpected request after throttling: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/branches/nifi-orders-dev":
					w.WriteHeader(http.StatusNotFound)
				case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/branches/main":
					writeProviderResponse(t, w, fmt.Sprintf(`{"commit":{"sha":%q}}`, sourceSHA))
				case r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/git/refs":
					throttled.Store(true)
					if tt.retryAfter != "" {
						w.Header().Set("Retry-After", tt.retryAfter)
					}
					w.Header().Set("X-RateLimit-Remaining", "250")
					w.WriteHeader(tt.status)
					writeProviderResponse(t, w, fmt.Sprintf(`{"message":%q}`, tt.message))
				default:
					t.Errorf("unexpected provider request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
				}
			}))
			defer provider.Close()
			app := fiber.New()
			branches := service.NewBranches("github", "owner/repo", gitprovider.NewGitHub(provider.URL, "git-token"))
			RegisterBranchRoutes(app, branches, "service-token")
			response := callBranches(t, app, "service-token", `{"namespace":"orders-dev"}`)
			assertAPIError(t, response, apiError{http.StatusBadGateway, "PROVIDER_ERROR", wantProviderErrorMessage})
			if !throttled.Load() {
				t.Error("provider did not receive the branch creation request")
			}
		})
	}
}

func assertAPIError(t *testing.T, response *http.Response, want apiError) {
	t.Helper()
	var result apiError
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
		t.Fatalf("decode API error response: %v", err)
	}
	result.status = response.StatusCode
	if result != want {
		t.Fatalf("API error response = %+v, want %+v", result, want)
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
	return callBranchesWithContentType(t, app, token, "application/json", body)
}

func callBranchesWithContentType(t *testing.T, app *fiber.App, token, contentType, body string) *http.Response {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/branches", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+token)
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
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

func TestBranchRequestBodyLimit(t *testing.T) {
	app := fiber.New(fiber.Config{BodyLimit: 10 << 20, ErrorHandler: APIErrorHandler})
	RegisterBranchRoutes(app, service.NewBranches("github", "owner/repo", nil), "service-token")
	const prefix = `{"namespace":"orders-dev","sourceBranch":"`
	const suffix = `"}`
	body := prefix + strings.Repeat("x", (8<<10)-len(prefix)-len(suffix)+1) + suffix
	for _, token := range []string{"service-token", "wrong-token"} {
		t.Run(token, func(t *testing.T) {
			response := callBranches(t, app, token, body)
			if response.StatusCode != http.StatusRequestEntityTooLarge {
				t.Errorf("branch request size %d, token %q: HTTP %d, want 413", len(body), token, response.StatusCode)
			}
		})
	}
	t.Run("compressed body", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/branches", bytes.NewReader(gzipBody(t, body)))
		request.Header.Set("Authorization", "Bearer service-token")
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Content-Encoding", "gzip")
		response, err := app.Test(request, -1)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if closeErr := response.Body.Close(); closeErr != nil {
				t.Errorf("close branch response body: %v", closeErr)
			}
		}()
		if response.StatusCode != http.StatusRequestEntityTooLarge {
			t.Errorf("branch decoded body size %d: HTTP %d, want 413", len(body), response.StatusCode)
		}
	})
}
