package gitprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
	"github.com/netcracker/qubership-core-lib-go/v3/logging"
)

var logger = logging.GetLogger("gitprovider")

const (
	checkRepository = "checking the repository"
	readBranch      = "reading the branch"
	createBranch    = "creating the branch"
)

type gitAPI struct {
	provider string
	baseURL  string
	token    string
	client   *http.Client
}

func newAPI(provider, baseURL, token string) gitAPI {
	return gitAPI{
		provider: provider,
		baseURL:  baseURL,
		token:    token,
		client: &http.Client{
			Timeout: 8 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (api gitAPI) request(ctx context.Context, operation, method, path string, body any, result any) error {
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			logger.ErrorC(ctx, "Git provider %s failed to encode request for %s (%T)", api.provider, operation, err)
			return err
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, api.baseURL+path, payload)
	if err != nil {
		logger.ErrorC(ctx, "Git provider %s failed to build request for %s (%T)", api.provider, operation, err)
		return err
	}
	req.Header.Set("Authorization", "Bearer "+api.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := api.client.Do(req)
	if err != nil {
		cause := errors.Unwrap(err)
		if cause == nil {
			cause = err
		}
		logger.ErrorC(ctx, "Git provider %s request failed for %s (%T)", api.provider, operation, cause)
		return err
	}
	defer func() {
		if closeErr := response.Body.Close(); closeErr != nil {
			logger.WarnC(ctx, "Git provider %s failed to close response for %s (%T)", api.provider, operation, closeErr)
		}
	}()
	status := response.StatusCode
	if status/100 != 2 {
		if method == http.MethodGet && status == http.StatusNotFound {
			logger.DebugC(ctx, "Git provider %s returned HTTP %d for %s", api.provider, status, operation)
		} else {
			logger.ErrorC(ctx, "Git provider %s returned HTTP %d for %s", api.provider, status, operation)
		}
		return api.upstreamFailure(operation, response)
	}
	if result == nil {
		_, err = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
	} else {
		err = json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(result)
	}
	if err != nil {
		logger.ErrorC(ctx, "Git provider %s failed to read HTTP %d response for %s (%T)", api.provider, status, operation, err)
	}
	return err
}

func (api gitAPI) upstreamFailure(operation string, response *http.Response) error {
	status := response.StatusCode
	switch status {
	case http.StatusNotFound:
		return entity.ErrGitNotFound
	case http.StatusUnauthorized:
		return &entity.GitAuthenticationError{Operation: operation}
	case http.StatusTooManyRequests:
		return entity.ErrGitRateLimited
	case http.StatusForbidden:
		if response.Header.Get("X-RateLimit-Remaining") == "0" || response.Header.Get("Retry-After") != "" {
			return entity.ErrGitRateLimited
		}
		if api.provider == "github" && githubRateLimitMessage(response.Body) {
			return entity.ErrGitRateLimited
		}
		return entity.ErrBranchForbidden
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		data, readErr := io.ReadAll(io.LimitReader(response.Body, 4096))
		if readErr != nil {
			return fmt.Errorf("read git API error response (HTTP %d): %w", status, readErr)
		}
		message := strings.ToLower(string(data))
		for _, reason := range []string{"protected branch", "repository rule", "not allowed to create", "not allowed to push"} {
			if strings.Contains(message, reason) {
				return entity.ErrBranchForbidden
			}
		}
	}
	return fmt.Errorf("git API returned HTTP %d: %w", status, entity.ErrGitProvider)
}

func githubRateLimitMessage(body io.Reader) bool {
	var response struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 4096)).Decode(&response); err != nil {
		return false
	}
	message := strings.ToLower(response.Message)
	return strings.Contains(message, "secondary rate limit") || strings.Contains(message, "api rate limit exceeded")
}

func (api gitAPI) checkedSHA(ctx context.Context, operation, sha string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	if len(sha) == 40 || len(sha) == 64 {
		if strings.IndexFunc(sha, func(r rune) bool {
			return !strings.ContainsRune("0123456789abcdef", r)
		}) == -1 {
			return sha, nil
		}
	}
	logger.ErrorC(ctx, "Git provider %s returned an invalid commit SHA for %s", api.provider, operation)
	return "", errors.New("git API did not return a full commit SHA")
}
