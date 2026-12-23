// Package gitprovider implements GitHub and GitLab REST operations for the Git service.
package gitprovider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	// Allow for base64 encoding and branch/SHA fields added to a 10 MiB single import.
	maxGitResponseSize = 64 << 20
)

type gitAPI struct {
	provider          string
	baseURL           string
	token             string
	client            *http.Client
	unlimitedJSONBody bool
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
	_, err := api.requestWithHeaders(ctx, operation, method, path, body, result)
	return err
}

func (api gitAPI) requestWithHeaders(ctx context.Context, operation, method, path string, body any, result any) (http.Header, error) {
	return api.requestWithAccept(ctx, operation, method, path, body, result, "application/json")
}

// requestWithAccept decodes successful JSON responses with the client's response-size limit, if enabled.
func (api gitAPI) requestWithAccept(ctx context.Context, operation, method, path string, body any, result any, accept string) (http.Header, error) {
	if err := ctx.Err(); err != nil {
		return nil, &entity.GitRequestNotSentError{Cause: err}
	}
	var payload io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			logger.ErrorC(ctx, "Git provider %s failed to encode request for %s (%T)", api.provider, operation, err)
			return nil, &entity.GitRequestNotSentError{Cause: err}
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, api.baseURL+path, payload)
	if err != nil {
		logger.ErrorC(ctx, "Git provider %s failed to build request for %s (%T)", api.provider, operation, err)
		return nil, &entity.GitRequestNotSentError{Cause: err}
	}
	req.Header.Set("Authorization", "Bearer "+api.token)
	req.Header.Set("Accept", accept)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if err := ctx.Err(); err != nil {
		return nil, &entity.GitRequestNotSentError{Cause: err}
	}
	response, err := api.client.Do(req)
	if err != nil {
		cause := errors.Unwrap(err)
		if cause == nil {
			cause = err
		}
		logger.ErrorC(ctx, "Git provider %s request failed for %s (%T)", api.provider, operation, cause)
		return nil, err
	}
	defer func() {
		if closeErr := response.Body.Close(); closeErr != nil {
			logger.WarnC(ctx, "Git provider %s failed to close response for %s (%T)", api.provider, operation, closeErr)
		}
	}()
	status := response.StatusCode
	if status/100 != 2 {
		if (method == http.MethodGet || method == http.MethodHead) && status == http.StatusNotFound {
			logger.DebugC(ctx, "Git provider %s returned HTTP %d for %s", api.provider, status, operation)
		} else {
			logger.ErrorC(ctx, "Git provider %s returned HTTP %d for %s", api.provider, status, operation)
		}
		return response.Header, api.upstreamFailure(operation, method, response)
	}
	if result == nil {
		_, err = io.Copy(io.Discard, io.LimitReader(response.Body, 64<<10))
	} else {
		var reader io.Reader = response.Body
		if !api.unlimitedJSONBody {
			reader = io.LimitReader(reader, maxGitResponseSize+1)
		}
		data, readErr := io.ReadAll(reader)
		switch {
		case readErr != nil:
			err = readErr
		case !api.unlimitedJSONBody && len(data) > maxGitResponseSize:
			err = entity.ErrGitProvider
		default:
			err = json.Unmarshal(data, result)
		}
	}
	if err != nil {
		logger.ErrorC(ctx, "Git provider %s failed to read HTTP %d response for %s (%T)", api.provider, status, operation, err)
	}
	return response.Header, err
}

func (api gitAPI) upstreamFailure(operation, method string, response *http.Response) error {
	status := response.StatusCode
	switch status {
	case http.StatusNotFound:
		return entity.ErrGitNotFound
	case http.StatusUnauthorized:
		return &entity.GitAuthenticationError{Operation: operation}
	case http.StatusTooManyRequests:
		return entity.ErrGitRateLimited
	case http.StatusForbidden:
		if response.Header.Get("X-RateLimit-Remaining") == "0" || response.Header.Get("RateLimit-Remaining") == "0" || response.Header.Get("Retry-After") != "" {
			return entity.ErrGitRateLimited
		}
		data, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		if rateLimitMessage(bytes.NewReader(data)) {
			return entity.ErrGitRateLimited
		}
		return &entity.GitPermissionError{
			Operation: operation, Write: method != http.MethodGet && method != http.MethodHead,
			Global: globalPermissionDenial(strings.ToLower(string(data)), response.Header),
		}
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		data, readErr := io.ReadAll(io.LimitReader(response.Body, 4096))
		if readErr != nil {
			return &entity.GitHTTPError{Status: status}
		}
		message := strings.ToLower(string(data))
		for _, reason := range []string{"protected branch", "repository rule", "not allowed to create", "not allowed to push"} {
			if strings.Contains(message, reason) {
				return &entity.GitPermissionError{
					Operation: operation, Write: method != http.MethodGet && method != http.MethodHead,
					Global: globalPermissionDenial(message, response.Header),
				}
			}
		}
	}
	return &entity.GitHTTPError{Status: status}
}

func globalPermissionDenial(message string, headers http.Header) bool {
	return strings.Contains(message, "protected branch") || strings.Contains(message, "not allowed to push") ||
		strings.Contains(message, "resource not accessible by integration") || strings.Contains(message, "resource not accessible by personal access token") ||
		strings.Contains(strings.ToLower(headers.Get("WWW-Authenticate")), "insufficient_scope")
}

func rateLimitMessage(body io.Reader) bool {
	var response struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 4096)).Decode(&response); err != nil {
		return false
	}
	message := strings.ToLower(response.Message)
	return strings.Contains(message, "secondary rate limit") || strings.Contains(message, "api rate limit exceeded") || strings.Contains(message, "rate limit exceeded")
}

func (api gitAPI) checkedSHA(ctx context.Context, operation, sha string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	if entity.ValidGitSHA(sha) {
		return sha, nil
	}
	logger.ErrorC(ctx, "Git provider %s returned an invalid commit SHA for %s", api.provider, operation)
	return "", errors.New("git API did not return a full commit SHA")
}
