package controller

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/service"
	"github.com/gofiber/fiber/v2"
	"github.com/valyala/fasthttp"
)

const importRoute = "/api/v1/flow/import"

var (
	flowLimitExceeded = apiError{http.StatusRequestEntityTooLarge, "FLOW_FILE_LIMIT_EXCEEDED", "The flow request exceeds the 10 MiB size limit."}
	invalidFlowPath   = apiError{http.StatusBadRequest, "INVALID_REQUEST", "Specify one path segment each for bucketName and flowName. Remove .json from flowName."}
)

// APIErrorHandler renders import body-limit errors even if Fiber rejects the
// request before dispatching it to the import handler.
func APIErrorHandler(c *fiber.Ctx, err error) error {
	var failure *fiber.Error
	if errors.As(err, &failure) && failure.Code == http.StatusRequestEntityTooLarge &&
		c.Method() == http.MethodPost && (c.Path() == importRoute || strings.HasPrefix(c.Path(), importRoute+"/")) {
		return writeFlowError(c, flowLimitExceeded, nil)
	}
	return fiber.DefaultErrorHandler(c, err)
}

// RegisterFlowRoutes registers the flow import endpoint with bearer token authentication.
func RegisterFlowRoutes(app *fiber.App, flows service.Flows, serviceToken string) {
	handler := importFlow(flows, serviceToken)
	app.Post(importRoute, handler)
	app.Post(importRoute+"/*", handler)
}

func importFlow(flows service.Flows, serviceToken string) fiber.Handler {
	tokenHash := sha256.Sum256([]byte(serviceToken))
	return func(c *fiber.Ctx) error {
		if !validServiceToken(c, tokenHash) {
			c.Set(fiber.HeaderWWWAuthenticate, "Bearer")
			return writeFlowError(c, unauthenticated, nil)
		}
		if !jsonContentType(c) {
			return writeFlowError(c, invalidContentType, nil)
		}
		path, rawQuery, _ := strings.Cut(c.OriginalURL(), "?")
		parts := strings.Split(strings.TrimPrefix(path, importRoute+"/"), "/")
		if len(parts) != 2 {
			return writeFlowError(c, invalidFlowPath, nil)
		}
		bucket, bucketErr := url.PathUnescape(parts[0])
		flowName, flowErr := url.PathUnescape(parts[1])
		if bucketErr != nil || flowErr != nil || !entity.ValidFlowSegment(bucket) || !entity.ValidFlowName(flowName) {
			return writeFlowError(c, invalidFlowPath, nil)
		}
		query, err := url.ParseQuery(rawQuery)
		namespaces := query["namespace"]
		if err != nil || len(query) != 1 || len(namespaces) != 1 || !entity.ValidNamespace(namespaces[0]) {
			return writeFlowError(c, apiError{400, "INVALID_REQUEST", "Specify one valid namespace query parameter."}, nil)
		}
		body, err := readBoundedBody(c, entity.MaxFlowSize)
		switch {
		case errors.Is(err, fasthttp.ErrBodyTooLarge):
			return writeFlowError(c, flowLimitExceeded, nil)
		case errors.Is(err, fasthttp.ErrContentEncodingUnsupported):
			return writeFlowError(c, apiError{400, "INVALID_REQUEST", "Set Content-Encoding to a supported single content coding."}, nil)
		case err != nil:
			return writeFlowError(c, apiError{400, "INVALID_FLOW_FILE", "The compressed flow request could not be decoded."}, nil)
		}
		flow, err := entity.DecodeFlow(body)
		if err != nil {
			return writeFlowError(c, flowError(err), nil)
		}

		ctx, cancel := context.WithTimeout(c.UserContext(), 35*time.Second)
		defer cancel()
		result, err := flows.Import(ctx, entity.FlowImportRequest{
			Namespace: namespaces[0], BucketName: bucket, FlowName: flowName, Flow: flow,
		})
		if err != nil {
			var childError *entity.ChildReferenceError
			var reference map[string]any
			if errors.As(err, &childError) {
				reference = childError.Reference
			}
			return writeFlowError(c, flowError(err), reference)
		}
		return c.Status(http.StatusOK).JSON(result)
	}
}

func writeFlowError(c *fiber.Ctx, failure apiError, reference map[string]any) error {
	logAPIError(c, "POST "+importRoute, failure)
	body := struct {
		Code           string         `json:"code"`
		Message        string         `json:"message"`
		ChildReference map[string]any `json:"childReference,omitempty"`
	}{failure.Code, failure.Message, reference}
	return c.Status(failure.status).JSON(body)
}

func flowError(err error) apiError {
	var authError *entity.GitAuthenticationError
	var permissionError *entity.GitPermissionError
	switch {
	case errors.As(err, &authError):
		return gitAuthenticationError(authError)
	case errors.Is(err, entity.ErrInvalidFlowRequest), errors.Is(err, entity.ErrInvalidCoordinates):
		return apiError{400, "INVALID_REQUEST", "The flow import parameters or child coordinates contain a missing or invalid field."}
	case errors.Is(err, entity.ErrInvalidFlowFile):
		return apiError{400, "INVALID_FLOW_FILE", "The request body must contain a valid JSON object."}
	case errors.Is(err, entity.ErrRepositoryNotFound):
		return repositoryNotFound
	case errors.Is(err, entity.ErrTargetBranchNotFound):
		return apiError{404, "TARGET_BRANCH_NOT_FOUND", "The target namespace branch could not be found."}
	case errors.As(err, &permissionError):
		return apiError{403, "IMPORT_FORBIDDEN", "The configured Git credentials or repository rules forbid this import."}
	case errors.Is(err, entity.ErrTargetBranchChanged):
		return apiError{409, "TARGET_BRANCH_CHANGED", "The verified Git snapshot or confirmed import commit is no longer reachable from the target branch. Retry the import."}
	case errors.Is(err, entity.ErrTargetPathConflict):
		return apiError{409, "TARGET_PATH_CONFLICT", "The destination or an ancestor conflicts with an existing Git entry."}
	case errors.Is(err, entity.ErrChildFlowNotFound):
		return apiError{422, "CHILD_FLOW_NOT_FOUND", "Could not find the referenced child flow on the target branch. Check that the child was imported into this namespace."}
	case errors.Is(err, entity.ErrChildFlowVersionNotFound):
		return apiError{422, "CHILD_FLOW_VERSION_NOT_FOUND", "Could not find a commit for the referenced child flow on the target branch."}
	case errors.Is(err, entity.ErrGitRateLimited):
		return apiError{502, "PROVIDER_ERROR", "The Git provider rate limit was exceeded. Retry after the limit resets."}
	default:
		return providerError
	}
}
