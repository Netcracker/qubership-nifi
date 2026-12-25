// Package controller exposes the Git service HTTP API and validates incoming requests.
package controller

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/service"
	"github.com/gofiber/fiber/v2"
	"github.com/netcracker/qubership-core-lib-go/v3/logging"
	"github.com/valyala/fasthttp"
)

const maxBranchRequestSize = 8 << 10

type branchRequestBody struct {
	Namespace    string         `json:"namespace"`
	SourceBranch optionalString `json:"sourceBranch"`
}

type optionalString struct {
	value *string
}

// UnmarshalJSON rejects explicit null values so callers can distinguish them from omitted fields.
func (field *optionalString) UnmarshalJSON(data []byte) error {
	var value *string
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	if value == nil {
		return entity.ErrInvalidBranchRequest
	}
	field.value = value
	return nil
}

type apiError struct {
	status  int
	Code    string `json:"code"`
	Message string `json:"message"`
}

var (
	logger             = logging.GetLogger("controller")
	invalidRequest     = apiError{http.StatusBadRequest, "INVALID_REQUEST", "The request contains a missing or invalid field."}
	invalidContentType = apiError{http.StatusBadRequest, "INVALID_REQUEST", "Set the Content-Type header to application/json."}
	unauthenticated    = apiError{http.StatusUnauthorized, "UNAUTHENTICATED", "A valid service token is required."}
	forbidden          = apiError{http.StatusForbidden, "BRANCH_CREATION_FORBIDDEN", "The configured Git credentials or repository rules forbid branch creation."}
	repositoryNotFound = apiError{http.StatusNotFound, "REPOSITORY_NOT_FOUND", "The target repository could not be found."}
	sourceNotFound     = apiError{http.StatusNotFound, "SOURCE_BRANCH_NOT_FOUND", "The source branch could not be found."}
	providerError      = apiError{http.StatusBadGateway, "PROVIDER_ERROR", "The Git provider did not confirm the result."}
)

// RegisterBranchRoutes registers the branch creation endpoint with bearer token authentication.
func RegisterBranchRoutes(app *fiber.App, branches service.Branches, serviceToken string) {
	app.Post("/api/v1/branches", createBranch(branches, serviceToken))
}

func createBranch(branches service.Branches, serviceToken string) fiber.Handler {
	tokenHash := sha256.Sum256([]byte(serviceToken))
	return func(c *fiber.Ctx) error {
		if len(c.BodyRaw()) > maxBranchRequestSize {
			return fiber.ErrRequestEntityTooLarge
		}
		if !validServiceToken(c, tokenHash) {
			c.Set(fiber.HeaderWWWAuthenticate, "Bearer")
			return writeBranchError(c, unauthenticated)
		}

		if !jsonContentType(c) {
			return writeBranchError(c, invalidContentType)
		}

		data, err := readBoundedBody(c, maxBranchRequestSize)
		if errors.Is(err, fasthttp.ErrBodyTooLarge) {
			return fiber.ErrRequestEntityTooLarge
		}
		if err != nil {
			return writeBranchError(c, invalidRequest)
		}
		var body branchRequestBody
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&body) != nil || decoder.Decode(new(any)) != io.EOF {
			return writeBranchError(c, invalidRequest)
		}

		ctx, cancel := context.WithTimeout(c.UserContext(), 35*time.Second)
		defer cancel()
		result, err := branches.Ensure(ctx, entity.BranchRequest{
			Namespace:    body.Namespace,
			SourceBranch: body.SourceBranch.value,
		})
		if err != nil {
			return writeBranchError(c, branchError(err))
		}
		if result.BranchCreated {
			c.Status(http.StatusCreated)
		}
		return c.JSON(result)
	}
}

func writeBranchError(c *fiber.Ctx, failure apiError) error {
	logAPIError(c, "POST /api/v1/branches", failure)
	return c.Status(failure.status).JSON(failure)
}

func logAPIError(c *fiber.Ctx, route string, failure apiError) {
	ctx := c.UserContext()
	const message = "%s returned HTTP %d (%s)"
	if failure.status >= http.StatusInternalServerError {
		logger.ErrorC(ctx, message, route, failure.status, failure.Code)
	} else {
		logger.WarnC(ctx, message, route, failure.status, failure.Code)
	}
}

func branchError(err error) apiError {
	var authError *entity.GitAuthenticationError
	var permissionError *entity.GitPermissionError
	switch {
	case errors.As(err, &authError):
		return gitAuthenticationError(authError)
	case errors.Is(err, entity.ErrInvalidBranchRequest):
		return invalidRequest
	case errors.As(err, &permissionError):
		if permissionError.Write {
			return forbidden
		}
		return apiError{
			status: http.StatusForbidden,
			Code:   "PROVIDER_ACCESS_FORBIDDEN",
			Message: "The Git provider denied access while " + permissionError.Operation +
				". Ask the service operator to check repository read permissions for GIT_TOKEN.",
		}
	case errors.Is(err, entity.ErrRepositoryNotFound):
		return repositoryNotFound
	case errors.Is(err, entity.ErrSourceBranchNotFound):
		return sourceNotFound
	default:
		return providerError
	}
}

func validServiceToken(c *fiber.Ctx, tokenHash [32]byte) bool {
	scheme, token, _ := strings.Cut(c.Get(fiber.HeaderAuthorization), " ")
	actual := sha256.Sum256([]byte(token))
	return strings.EqualFold(scheme, "Bearer") && subtle.ConstantTimeCompare(tokenHash[:], actual[:]) == 1
}

func jsonContentType(c *fiber.Ctx) bool {
	mediaType, _, err := mime.ParseMediaType(c.Get(fiber.HeaderContentType))
	return err == nil && mediaType == "application/json"
}

func gitAuthenticationError(authError *entity.GitAuthenticationError) apiError {
	return apiError{
		status: http.StatusBadGateway,
		Code:   "PROVIDER_AUTHENTICATION_FAILED",
		Message: "The Git provider rejected the credentials while " + authError.Operation +
			". Ask the service operator to check GIT_TOKEN.",
	}
}
