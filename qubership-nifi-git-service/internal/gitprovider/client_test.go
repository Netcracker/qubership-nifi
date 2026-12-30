package gitprovider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
)

func TestGitAPIDistinguishesRequestsNotSentFromTransportErrors(t *testing.T) {
	const baseURL = "https://gitlab.example.com/api/v4"
	transportError := errors.New("connection interrupted")
	tests := []struct {
		name             string
		baseURL          string
		body             any
		cancel           bool
		wantNotSent      bool
		wantTransportUse int
	}{
		{"request body cannot be encoded", baseURL, make(chan int), false, true, 0},
		{"invalid request URL", "://invalid", map[string]string{}, false, true, 0},
		{"context canceled before dispatch", baseURL, map[string]string{}, true, true, 0},
		{"transport failed after dispatch", baseURL, map[string]string{}, false, false, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			api := newAPI("gitlab", tt.baseURL, "test-token")
			var transportUse int
			api.client.Transport = gitTestTransport(func(*http.Request) (*http.Response, error) {
				transportUse++
				return nil, transportError
			})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.cancel {
				cancel()
			}
			err := api.request(ctx, writeFile, http.MethodPost, "/projects/1/repository/commits", tt.body, nil)
			var notSent *entity.GitRequestNotSentError
			if err == nil || errors.As(err, &notSent) != tt.wantNotSent {
				t.Errorf("request() error = %v (not sent: %t), want error (not sent: %t)", err, notSent != nil, tt.wantNotSent)
			}
			if transportUse != tt.wantTransportUse {
				t.Errorf("transport calls = %d, want %d", transportUse, tt.wantTransportUse)
			}
		})
	}
}

func TestGitAPIPreservesWriteRejectionStatusWhenBodyCannotBeRead(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnprocessableEntity} {
		api := newAPI("gitlab", "https://gitlab.example.com/api/v4", "test-token")
		api.client.Transport = gitTestTransport(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Body: io.NopCloser(iotest.ErrReader(errors.New("incomplete response body")))}, nil
		})
		err := api.request(t.Context(), writeFile, http.MethodPost, "/projects/1/repository/commits", nil, nil)
		var rejection *entity.GitHTTPError
		if !errors.As(err, &rejection) || rejection.Status != status {
			t.Errorf("request() with HTTP %d = %v, want GitHTTPError with status %d", status, err, status)
		}
	}
}

func TestGitAPIMalformedSuccessfulWriteResponseIsNotLocalFailure(t *testing.T) {
	api := newAPI("gitlab", "https://gitlab.example.com/api/v4", "test-token")
	api.client.Transport = gitTestTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader(`{`))}, nil
	})
	var result struct{ ID string }
	err := api.request(t.Context(), writeFile, http.MethodPost, "/projects/1/repository/commits", nil, &result)
	var notSent *entity.GitRequestNotSentError
	if err == nil || errors.As(err, &notSent) {
		t.Errorf("request() after malformed success response = %v, want response decoding error", err)
	}
}

func TestGitAPIIdentifiesScopeOfWritePermissionDenied(t *testing.T) {
	api := newAPI("github", "https://github.example.com/api/v3", "test-token")
	tests := []struct {
		name   string
		status int
		body   string
		header http.Header
		global bool
	}{
		{"protected branch", http.StatusBadRequest, `{"message":"You are not allowed to push into this protected branch"}`, nil, true},
		{"GitHub token permissions", http.StatusForbidden, `{"message":"Resource not accessible by personal access token"}`, nil, true},
		{"GitHub App permissions", http.StatusForbidden, `{"message":"Resource not accessible by integration"}`, nil, true},
		{"insufficient scope", http.StatusForbidden, `{"error":"insufficient_scope"}`, http.Header{"Www-Authenticate": {`Bearer error="insufficient_scope"`}}, true},
		{"repository rule", http.StatusUnprocessableEntity, `{"message":"A repository rule blocks this path"}`, nil, false},
		{"unspecified write denial", http.StatusForbidden, `{"message":"Forbidden"}`, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := api.upstreamFailure(writeFile, http.MethodPut, &http.Response{
				StatusCode: tt.status, Header: tt.header, Body: io.NopCloser(strings.NewReader(tt.body)),
			})
			var permission *entity.GitPermissionError
			if !errors.As(err, &permission) {
				t.Fatalf("upstreamFailure() = %v, want GitPermissionError", err)
			}
			if !permission.Write || permission.Global != tt.global {
				t.Errorf("permission error = %+v, want write=true, global=%t", permission, tt.global)
			}
		})
	}
}

func TestGitClientsReadFilesAboveResponseSizeLimit(t *testing.T) {
	const (
		repository  = "owner/repo"
		path        = "nifi/versioned-flows/bucket/flow.json"
		ref         = "1111111111111111111111111111111111111111"
		blob        = "2222222222222222222222222222222222222222"
		encodedSize = (64 << 20) + 4
		decodedSize = encodedSize / 4 * 3
	)
	type flowReader interface {
		ReadFile(context.Context, string, string, string) (entity.GitFile, error)
		BranchSHA(context.Context, string, string) (string, error)
	}
	for _, provider := range []string{"github", "gitlab"} {
		t.Run(provider, func(t *testing.T) {
			transport := gitTestTransport(func(req *http.Request) (*http.Response, error) {
				var content string
				switch req.URL.Path {
				case "/repos/owner/repo/branches/dev":
					return largeGitFileResponse(fmt.Sprintf(`{"commit":{"sha":%q},"extra":"`, ref), encodedSize), nil
				case "/projects/owner/repo/repository/branches/dev":
					return largeGitFileResponse(fmt.Sprintf(`{"commit":{"id":%q},"extra":"`, ref), encodedSize), nil
				case "/repos/owner/repo/contents/" + path:
					content = fmt.Sprintf(`{"type":"file","path":%q,"sha":%q,"encoding":"none","content":""}`, path, blob)
				case "/repos/owner/repo/contents/nifi/versioned-flows/bucket":
					content = fmt.Sprintf(`{"type":"dir","entries":[{"type":"file","path":%q,"sha":%q}]}`, path, blob)
				case "/repos/owner/repo/git/blobs/" + blob:
					prefix := fmt.Sprintf(`{"sha":%q,"encoding":"base64","content":"`, blob)
					return largeGitFileResponse(prefix, encodedSize), nil
				case "/projects/owner/repo/repository/files/" + path:
					prefix := fmt.Sprintf(`{"file_path":%q,"blob_id":%q,"commit_id":%q,"last_commit_id":%q,"encoding":"base64","content":"`, path, blob, ref, ref)
					return largeGitFileResponse(prefix, encodedSize), nil
				case "/projects/owner/repo/repository/tree":
					content = fmt.Sprintf(`[{"path":%q,"name":"flow.json","type":"blob","mode":"100644","id":%q}]`, path, blob)
				default:
					return nil, fmt.Errorf("unexpected Git API path %s", req.URL.Path)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(content))}, nil
			})
			var git flowReader
			if provider == "github" {
				api := NewGitHub("https://github.example.com", "test-token")
				api.client.Transport = transport
				git = api
			} else {
				api := NewGitLab("https://gitlab.example.com", "test-token")
				api.client.Transport = transport
				git = api
			}
			file, err := git.ReadFile(t.Context(), repository, ref, path)
			if err != nil || len(file.Content) != decodedSize {
				t.Fatalf("ReadFile() = %d bytes, %v; want %d bytes, nil", len(file.Content), err, decodedSize)
			}
			if file.Content[0] != 0 || file.Content[len(file.Content)-1] != 0 {
				t.Errorf("decoded file starts with %d and ends with %d, want zero bytes", file.Content[0], file.Content[len(file.Content)-1])
			}
			if sha, err := git.BranchSHA(t.Context(), repository, "dev"); !errors.Is(err, entity.ErrGitProvider) {
				t.Errorf("BranchSHA() = %q, %v; want ErrGitProvider", sha, err)
			}
		})
	}
}

func largeGitFileResponse(prefix string, encodedSize int) *http.Response {
	body := io.MultiReader(strings.NewReader(prefix), io.LimitReader(repeatedByteReader('A'), int64(encodedSize)), strings.NewReader(`"}`))
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(body)}
}

type repeatedByteReader byte

func (r repeatedByteReader) Read(data []byte) (int, error) {
	for i := range data {
		data[i] = byte(r)
	}
	return len(data), nil
}

type gitTestTransport func(*http.Request) (*http.Response, error)

func (transport gitTestTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	return transport(request)
}
