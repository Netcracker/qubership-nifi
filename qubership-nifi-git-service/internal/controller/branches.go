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
)

type branchRequestBody struct {
	Namespace    string         `json:"namespace"`
	SourceBranch optionalString `json:"sourceBranch"`
}

type optionalString struct {
	value *string
}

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

func RegisterBranchRoutes(app *fiber.App, branches service.Branches, serviceToken string) {
	app.Post("/api/v1/branches", createBranch(branches, serviceToken))
}

func createBranch(branches service.Branches, serviceToken string) fiber.Handler {
	tokenHash := sha256.Sum256([]byte(serviceToken))
	return func(c *fiber.Ctx) error {
		scheme, token, _ := strings.Cut(c.Get(fiber.HeaderAuthorization), " ")
		actual := sha256.Sum256([]byte(token))
		if !strings.EqualFold(scheme, "Bearer") || subtle.ConstantTimeCompare(tokenHash[:], actual[:]) != 1 {
			c.Set(fiber.HeaderWWWAuthenticate, "Bearer")
			return writeBranchError(c, unauthenticated)
		}

		mediaType, _, mediaTypeErr := mime.ParseMediaType(c.Get(fiber.HeaderContentType))
		if mediaTypeErr != nil || mediaType != "application/json" {
			return writeBranchError(c, invalidContentType)
		}

		var body branchRequestBody
		decoder := json.NewDecoder(bytes.NewReader(c.Body()))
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
	ctx := c.UserContext()
	const message = "POST /api/v1/branches returned HTTP %d (%s)"
	if failure.status >= http.StatusInternalServerError {
		logger.ErrorC(ctx, message, failure.status, failure.Code)
	} else {
		logger.WarnC(ctx, message, failure.status, failure.Code)
	}
	return c.Status(failure.status).JSON(failure)
}

func branchError(err error) apiError {
	var authError *entity.GitAuthenticationError
	switch {
	case errors.As(err, &authError):
		return apiError{
			status: http.StatusBadGateway,
			Code:   "PROVIDER_AUTHENTICATION_FAILED",
			Message: "The Git provider rejected the credentials while " + authError.Operation +
				". Ask the service operator to check GIT_TOKEN.",
		}
	case errors.Is(err, entity.ErrInvalidBranchRequest):
		return invalidRequest
	case errors.Is(err, entity.ErrBranchForbidden):
		return forbidden
	case errors.Is(err, entity.ErrRepositoryNotFound):
		return repositoryNotFound
	case errors.Is(err, entity.ErrSourceBranchNotFound):
		return sourceNotFound
	default:
		return providerError
	}
}
