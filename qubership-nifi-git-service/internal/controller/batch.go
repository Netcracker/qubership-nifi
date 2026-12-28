package controller

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/service"
	"github.com/gofiber/fiber/v2"
	"github.com/valyala/fasthttp"
)

const (
	batchImportRoute   = "/api/v1/flow/batchImport"
	batchReadTimeout   = 2 * time.Minute
	batchImportTimeout = 15 * time.Minute
)

// RegisterBatchRoutes registers the authenticated batch import endpoint and its archive and flow size limits.
func RegisterBatchRoutes(app *fiber.App, flows service.Flows, serviceToken, archiveRoot string, maxArchiveSize, maxFlowSize int) error {
	if maxArchiveSize <= 0 || maxArchiveSize > entity.MaxBatchArchiveSize {
		return fmt.Errorf("BATCH_ARCHIVE_SIZE must be between 1 and %d bytes", entity.MaxBatchArchiveSize)
	}
	if maxFlowSize <= 0 || maxFlowSize > entity.MaxBatchFlowSize {
		return fmt.Errorf("BATCH_FLOW_SIZE must be between 1 and %d bytes", entity.MaxBatchFlowSize)
	}
	server := app.Server()
	server.DisablePreParseMultipartForm = true
	// fasthttp resets the request headers on oversized chunked bodies. Retain the
	// batch route until dispatch or server error handling.
	type batchRequestMarker struct{ expiry *time.Timer }
	var batchRequests sync.Map
	clearBatchRequest := func(header *fasthttp.RequestHeader) bool {
		if marker, found := batchRequests.LoadAndDelete(header); found {
			marker.(*batchRequestMarker).expiry.Stop()
			return true
		}
		return false
	}
	previousHandler := server.Handler
	server.Handler = func(ctx *fasthttp.RequestCtx) {
		clearBatchRequest(&ctx.Request.Header)
		previousHandler(ctx)
	}
	previousErrorHandler := server.ErrorHandler
	server.ErrorHandler = func(ctx *fasthttp.RequestCtx, err error) {
		if clearBatchRequest(&ctx.Request.Header) && errors.Is(err, fasthttp.ErrBodyTooLarge) {
			ctx.Request.Header.SetMethod(http.MethodPost)
			ctx.Request.SetRequestURI(batchImportRoute)
		}
		previousErrorHandler(ctx, err)
	}
	previous := server.HeaderReceived
	config := app.Config()
	server.HeaderReceived = func(header *fasthttp.RequestHeader) fasthttp.RequestConfig {
		clearBatchRequest(header)
		var requestConfig fasthttp.RequestConfig
		if previous != nil {
			requestConfig = previous(header)
		}
		if string(header.Method()) == http.MethodPost {
			var uri fasthttp.URI
			if err := uri.Parse(header.Host(), header.RequestURI()); err == nil {
				path := uri.PathOriginal()
				if config.UnescapePath {
					path = fasthttp.AppendUnquotedArg(nil, path)
				}
				if matchesBatchPath(string(path), config) {
					if header.ContentLength() == -1 {
						// A disconnected client may bypass both handlers. Expire that marker.
						marker := new(batchRequestMarker)
						marker.expiry = time.AfterFunc(batchReadTimeout+time.Minute, func() {
							batchRequests.CompareAndDelete(header, marker)
						})
						batchRequests.Store(header, marker)
					}
					requestConfig.MaxRequestBodySize = maxArchiveSize + entity.BatchMultipartOverhead
					requestConfig.ReadTimeout = batchReadTimeout
				}
			}
		}
		return requestConfig
	}
	app.Post(batchImportRoute, importBatch(flows, serviceToken, archiveRoot, maxArchiveSize, maxFlowSize))
	return nil
}

func matchesBatchPath(path string, config fiber.Config) bool {
	if !config.StrictRouting {
		path = strings.TrimRight(path, "/")
	}
	if config.CaseSensitive {
		return path == batchImportRoute
	}
	return strings.EqualFold(path, batchImportRoute)
}

func importBatch(flows service.Flows, serviceToken, archiveRoot string, maxArchiveSize, maxFlowSize int) fiber.Handler {
	tokenHash := sha256.Sum256([]byte(serviceToken))
	return func(c *fiber.Ctx) error {
		if !validServiceToken(c, tokenHash) {
			c.Set(fiber.HeaderWWWAuthenticate, "Bearer")
			return writeBatchError(c, unauthenticated, nil)
		}
		request, err := readBatchRequest(c, maxArchiveSize)
		if err != nil {
			return writeBatchImportError(c, err)
		}
		ctx, cancel := context.WithTimeout(c.UserContext(), batchImportTimeout)
		defer cancel()
		// fasthttp closes this context when the server starts shutting down.
		stopShutdown := context.AfterFunc(c.Context(), cancel)
		defer stopShutdown()
		result, err := flows.ImportBatch(ctx, request, archiveRoot, maxArchiveSize, maxFlowSize)
		if err != nil {
			return writeBatchImportError(c, err)
		}
		status := batchHTTPStatus(result)
		if status >= http.StatusBadRequest {
			logAPIError(c, "POST "+batchImportRoute, apiError{status, result.Code, result.Message})
		}
		return c.Status(status).JSON(result)
	}
}

func readBatchRequest(c *fiber.Ctx, maxArchiveSize int) (entity.BatchImportRequest, error) {
	if len(c.Request().URI().QueryString()) != 0 {
		return entity.BatchImportRequest{}, invalidBatchRequest("Send namespace and archive as multipart form fields.")
	}
	encodings := c.Request().Header.PeekAll(fiber.HeaderContentEncoding)
	if len(encodings) > 1 || (len(encodings) == 1 && !strings.EqualFold(strings.TrimSpace(string(encodings[0])), "identity")) {
		return entity.BatchImportRequest{}, invalidBatchRequest("The multipart request must use identity Content-Encoding.")
	}
	mediaType, params, err := mime.ParseMediaType(c.Get(fiber.HeaderContentType))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		return entity.BatchImportRequest{}, invalidBatchRequest("Set Content-Type to multipart/form-data with a boundary.")
	}
	body := c.BodyRaw()
	if len(body) > maxArchiveSize+entity.BatchMultipartOverhead {
		return entity.BatchImportRequest{}, batchRequestLimitError(maxArchiveSize)
	}
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	var request entity.BatchImportRequest
	var hasNamespace, hasArchive bool
	for {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return entity.BatchImportRequest{}, invalidBatchRequest("The multipart request is malformed.")
		}
		if len(part.Header.Values("Content-Disposition")) != 1 || len(part.Header.Values("Content-Transfer-Encoding")) != 0 {
			return entity.BatchImportRequest{}, invalidBatchRequest("The multipart part has invalid headers.")
		}
		disposition, fields, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		if err != nil || disposition != "form-data" {
			return entity.BatchImportRequest{}, invalidBatchRequest("The multipart part must have a form-data Content-Disposition.")
		}
		filename, isFile := fields["filename"]
		switch fields["name"] {
		case "namespace":
			if hasNamespace || isFile {
				return entity.BatchImportRequest{}, invalidBatchRequest("Specify exactly one namespace form field.")
			}
			data, err := io.ReadAll(io.LimitReader(part, 64))
			if err != nil || !entity.ValidNamespace(string(data)) {
				return entity.BatchImportRequest{}, invalidBatchRequest("Specify a valid namespace.")
			}
			request.Namespace = string(data)
			hasNamespace = true
		case "archive":
			if hasArchive || !isFile || strings.TrimSpace(filename) == "" {
				return entity.BatchImportRequest{}, invalidBatchRequest("Specify exactly one archive file part.")
			}
			partType, _, err := mime.ParseMediaType(part.Header.Get("Content-Type"))
			if err != nil || len(part.Header.Values("Content-Type")) != 1 || partType != "application/zip" {
				return entity.BatchImportRequest{}, invalidBatchRequest("Set the archive part Content-Type to application/zip.")
			}
			data, err := io.ReadAll(io.LimitReader(part, int64(maxArchiveSize)+1))
			if len(data) > maxArchiveSize {
				return entity.BatchImportRequest{}, archiveSizeLimitError(maxArchiveSize)
			}
			if err != nil {
				return entity.BatchImportRequest{}, invalidBatchRequest("The archive file part could not be read.")
			}
			request.Archive = data
			hasArchive = true
		default:
			return entity.BatchImportRequest{}, invalidBatchRequest("Send only namespace and archive multipart fields.")
		}
	}
	if !hasNamespace || !hasArchive {
		return entity.BatchImportRequest{}, invalidBatchRequest("Specify exactly one namespace form field and one archive file part.")
	}
	return request, nil
}

func invalidBatchRequest(message string) error {
	return &entity.BatchArchiveError{Cause: entity.ErrInvalidFlowRequest, Message: message}
}

func archiveSizeLimitError(max int) error {
	return &entity.BatchArchiveError{
		Cause: entity.ErrArchiveLimitExceeded, Message: "The uploaded ZIP exceeds the configured archive size limit.",
		Limit: "archive_size", Max: max,
	}
}

func batchRequestLimitError(max int) error {
	return &entity.BatchArchiveError{
		Cause: entity.ErrArchiveLimitExceeded, Message: "The multipart request exceeds the permitted ZIP size and multipart overhead.",
		Limit: "archive_size", Max: max,
	}
}

func writeBatchImportError(c *fiber.Ctx, err error) error {
	var archiveError *entity.BatchArchiveError
	errors.As(err, &archiveError)
	return writeBatchError(c, flowError(err), archiveError)
}

func writeBatchError(c *fiber.Ctx, failure apiError, archiveError *entity.BatchArchiveError) error {
	logAPIError(c, "POST "+batchImportRoute, failure)
	body := struct {
		Code      string  `json:"code"`
		Message   string  `json:"message"`
		EntryPath *string `json:"entryPath,omitempty"`
		Limit     string  `json:"limit,omitempty"`
		Max       int     `json:"max,omitempty"`
	}{Code: failure.Code, Message: failure.Message}
	if archiveError != nil {
		body.EntryPath = archiveError.EntryPath
		body.Limit = archiveError.Limit
		body.Max = archiveError.Max
	}
	return c.Status(failure.status).JSON(body)
}

func batchHTTPStatus(response entity.BatchImportResponse) int {
	if response.Status == entity.BatchStatusUnknown {
		return http.StatusBadGateway
	}
	if response.Code == "TARGET_BRANCH_CHANGED" {
		return http.StatusConflict
	}
	switch response.Status {
	case entity.BatchStatusSucceeded, entity.BatchStatusPartiallySucceeded:
		return http.StatusOK
	case entity.BatchStatusFailed:
		return http.StatusUnprocessableEntity
	default:
		return http.StatusBadGateway
	}
}
