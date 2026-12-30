package controller

import (
	"archive/zip"
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/service"
	"github.com/gofiber/fiber/v2"
	"github.com/valyala/fasthttp"
)

const testArchiveRoot = "flows"

type controllerZIPEntry struct {
	name string
	data []byte
}

func controllerZIP(t *testing.T, entries ...controllerZIPEntry) []byte {
	t.Helper()
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	for _, entry := range entries {
		file, err := writer.CreateHeader(&zip.FileHeader{Name: entry.name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(entry.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

type batchPart struct {
	name, filename, contentType string
	data                        []byte
}

func batchMultipart(t testing.TB, parts ...batchPart) ([]byte, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, part := range parts {
		fields := map[string]string{"name": part.name}
		if part.filename != "" {
			fields["filename"] = part.filename
		}
		header := textproto.MIMEHeader{"Content-Disposition": {mime.FormatMediaType("form-data", fields)}}
		if part.contentType != "" {
			header.Set("Content-Type", part.contentType)
		}
		field, err := writer.CreatePart(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := field.Write(part.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes(), writer.FormDataContentType()
}

func batchParts(archive []byte) []batchPart {
	return []batchPart{{name: "namespace", data: []byte("dev")}, {name: "archive", filename: "flows.zip", contentType: "application/zip", data: archive}}
}

func batchApp(t *testing.T, f importFixture, steps []importStep, max int) *fiber.App {
	t.Helper()
	return batchAppWithFlowLimit(t, f, steps, max, entity.DefaultBatchFlowSize)
}

func batchAppWithFlowLimit(t *testing.T, f importFixture, steps []importStep, max, maxFlowSize int) *fiber.App {
	t.Helper()
	git := f.git(t, steps)
	app := fiber.New(fiber.Config{BodyLimit: entity.MaxFlowSize, DisableStartupMessage: true, ErrorHandler: NewAPIErrorHandler(max), ReadTimeout: 40 * time.Second, WriteTimeout: 40 * time.Second})
	flows := service.NewFlows(f.provider, f.repository, git)
	RegisterFlowRoutes(app, flows, "service-token")
	RegisterBranchRoutes(app, service.NewBranches(f.provider, f.repository, git), "service-token")
	if err := RegisterBatchRoutes(app, flows, "service-token", testArchiveRoot, max, maxFlowSize); err != nil {
		t.Fatal(err)
	}
	return app
}

func batchCall(t *testing.T, app *fiber.App, target, token, contentType string, body []byte) *http.Response {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", contentType)
	response, err := app.Test(req, -1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	return response
}

type batchErrorBody struct {
	Code, Message, Limit, EntryPath string
	Max                             int
}

func assertBatchError(t *testing.T, response *http.Response, status int, code string) batchErrorBody {
	t.Helper()
	var failure batchErrorBody
	if err := json.NewDecoder(response.Body).Decode(&failure); err != nil || response.StatusCode != status || failure.Code != code || failure.Message == "" {
		t.Fatalf("response = %d, %+v, %v; want %d %s", response.StatusCode, failure, err, status, code)
	}
	return failure
}

func TestBatchMultipartValidation(t *testing.T) {
	archive := controllerZIP(t, controllerZIPEntry{"flows/orders/parent.json", []byte("{}")})
	valid := batchParts(archive)
	for _, tt := range []struct {
		name                     string
		parts                    []batchPart
		path, token, contentType string
		truncate                 bool
		status                   int
		code                     string
	}{
		{name: "unauthorized", parts: valid, token: "wrong", status: 401, code: "UNAUTHENTICATED"},
		{name: "wrong content type", parts: valid, contentType: "application/json"},
		{name: "missing boundary", parts: valid, contentType: "multipart/form-data"},
		{name: "query namespace", parts: valid, path: batchImportRoute + "?namespace=dev"},
		{name: "malformed multipart", parts: valid, truncate: true},
		{name: "missing namespace", parts: valid[1:]},
		{name: "missing archive", parts: valid[:1]},
		{name: "duplicate namespace", parts: []batchPart{valid[0], valid[0], valid[1]}},
		{name: "duplicate archive", parts: []batchPart{valid[0], valid[1], valid[1]}},
		{name: "invalid namespace", parts: []batchPart{{name: "namespace", data: []byte("../dev")}, valid[1]}},
		{name: "namespace exceeds 63 bytes", parts: []batchPart{{name: "namespace", data: []byte(strings.Repeat("a", 64))}, valid[1]}},
		{name: "namespace file", parts: []batchPart{{name: "namespace", filename: "ns", data: []byte("dev")}, valid[1]}},
		{name: "archive field", parts: []batchPart{valid[0], {name: "archive", contentType: "application/zip", data: archive}}},
		{name: "wrong archive type", parts: []batchPart{valid[0], {name: "archive", filename: "flows.zip", contentType: "text/plain", data: archive}}},
		{name: "unknown field", parts: []batchPart{valid[0], valid[1], {name: "other"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body, contentType := batchMultipart(t, tt.parts...)
			if tt.contentType != "" {
				contentType = tt.contentType
			}
			if tt.truncate {
				body = body[:len(body)-20]
			}
			if tt.path == "" {
				tt.path = batchImportRoute
			}
			if tt.token == "" {
				tt.token = "service-token"
			}
			if tt.status == 0 {
				tt.status, tt.code = 400, "INVALID_REQUEST"
			}
			response := batchCall(t, batchApp(t, importFixtures[1], nil, 1<<20), tt.path, tt.token, contentType, body)
			assertBatchError(t, response, tt.status, tt.code)
			if tt.status == 401 && response.Header.Get("WWW-Authenticate") != "Bearer" {
				t.Error("missing Bearer challenge")
			}
		})
	}
}

func TestBatchRejectsInvalidMultipartHeaders(t *testing.T) {
	archive := controllerZIP(t, controllerZIPEntry{"flows/orders/parent.json", []byte("{}")})
	body, contentType := batchMultipart(t, batchParts(archive)...)
	disposition := "Content-Disposition: " + mime.FormatMediaType("form-data", map[string]string{"name": "archive", "filename": "flows.zip"}) + "\r\n"
	const archiveType = "Content-Type: application/zip\r\n"
	const invalidHeaders = "The multipart part has invalid headers."
	const invalidArchiveType = "Set the archive part Content-Type to application/zip."
	const invalidRequestEncoding = "The multipart request must use identity Content-Encoding."
	for _, tt := range []struct {
		name, before, after, message string
		contentEncodings             []string
	}{
		{name: "encoded request", contentEncodings: []string{"gzip"}, message: invalidRequestEncoding},
		{name: "multiple request encodings", contentEncodings: []string{"identity", "gzip"}, message: invalidRequestEncoding},
		{name: "empty request encoding", contentEncodings: []string{""}, message: invalidRequestEncoding},
		{name: "duplicate content disposition", before: disposition, after: disposition + disposition, message: invalidHeaders},
		{name: "content transfer encoding", before: archiveType, after: archiveType + "Content-Transfer-Encoding: base64\r\n", message: invalidHeaders},
		{name: "empty content transfer encoding", before: archiveType, after: archiveType + "Content-Transfer-Encoding:\r\n", message: invalidHeaders},
		{name: "duplicate empty and nonempty content transfer encoding", before: archiveType, after: archiveType + "Content-Transfer-Encoding:\r\nContent-Transfer-Encoding: base64\r\n", message: invalidHeaders},
		{name: "empty archive filename", before: disposition, after: "Content-Disposition: form-data; name=archive; filename=\"\"\r\n", message: "Specify exactly one archive file part."},
		{name: "blank archive filename", before: disposition, after: "Content-Disposition: form-data; name=archive; filename=\" \"\r\n", message: "Specify exactly one archive file part."},
		{name: "missing archive content type", before: archiveType, message: invalidArchiveType},
		{name: "duplicate archive content type", before: archiveType, after: archiveType + archiveType, message: invalidArchiveType},
	} {
		t.Run(tt.name, func(t *testing.T) {
			requestBody := body
			if tt.before != "" {
				if count := bytes.Count(body, []byte(tt.before)); count != 1 {
					t.Fatalf("multipart fixture contains %d copies of %q, want 1", count, tt.before)
				}
				requestBody = bytes.Replace(body, []byte(tt.before), []byte(tt.after), 1)
			}
			app := batchApp(t, importFixtures[1], nil, len(archive))
			req := httptest.NewRequest(http.MethodPost, batchImportRoute, bytes.NewReader(requestBody))
			req.Header.Set("Authorization", "Bearer service-token")
			req.Header.Set("Content-Type", contentType)
			for _, encoding := range tt.contentEncodings {
				req.Header.Add("Content-Encoding", encoding)
			}
			response, err := app.Test(req, -1)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = response.Body.Close() })
			failure := assertBatchError(t, response, http.StatusBadRequest, "INVALID_REQUEST")
			if failure.Message != tt.message {
				t.Errorf("response message = %q, want %q", failure.Message, tt.message)
			}
		})
	}
}

func TestBatchAcceptsIdentityContentEncoding(t *testing.T) {
	f := importFixtures[1]
	archive := controllerZIP(t, controllerZIPEntry{"flows/orders/parent.json", []byte("{}")})
	body, contentType := batchMultipart(t, batchParts(archive)...)
	steps := append(f.begin(), f.parent(importHead, "", "")...)
	steps = append(steps, f.head(importHead), f.write("{}", false, http.StatusCreated), f.head(importNext))
	app := batchApp(t, f, steps, len(archive))
	req := httptest.NewRequest(http.MethodPost, batchImportRoute, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer service-token")
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Content-Encoding", "identity")
	response, err := app.Test(req, -1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	assertBatchResult(t, response, f, http.StatusOK, entity.BatchStatusSucceeded, "", entity.BatchFlowStatusCommitted)
}

func TestBatchAcceptsMaximumLengthNamespace(t *testing.T) {
	f := importFixtures[1]
	archive := controllerZIP(t, controllerZIPEntry{"flows/orders/parent.json", []byte("{}")})
	parts := batchParts(archive)
	namespace := strings.Repeat("a", 63)
	parts[0].data = []byte(namespace)
	body, contentType := batchMultipart(t, parts...)
	steps := []importStep{f.repositoryStep(f.repository, http.StatusOK), f.branchStep(f.repository, "nifi-"+namespace, "", http.StatusNotFound)}
	response := batchCall(t, batchApp(t, f, steps, len(archive)), batchImportRoute, "service-token", contentType, body)
	assertBatchError(t, response, http.StatusNotFound, "TARGET_BRANCH_NOT_FOUND")
}

func TestBatchPreflightErrors(t *testing.T) {
	damagedDirectory := controllerZIP(t, controllerZIPEntry{"flows/orders/", nil}, controllerZIPEntry{"flows/orders/parent.json", []byte("{}")})
	damagedDirectory[0] = 0
	for _, tt := range []struct {
		name, entryPath, code string
		archive               []byte
		status, max           int
	}{
		{name: "invalid ZIP", archive: []byte("not a zip"), status: 400, code: "INVALID_ARCHIVE"},
		{name: "invalid path", archive: controllerZIP(t, controllerZIPEntry{"../flow.json", []byte("{}")}), status: 400, code: "INVALID_ARCHIVE", entryPath: "../flow.json"},
		{name: "corrupt directory header", archive: damagedDirectory, status: 400, code: "INVALID_ARCHIVE", entryPath: "flows/orders/"},
		{name: "invalid JSON", archive: controllerZIP(t, controllerZIPEntry{"flows/orders/parent.json", []byte("{")}), status: 400, code: "INVALID_FLOW_FILE", entryPath: "flows/orders/parent.json"},
		{name: "cyclic dependency", archive: controllerZIP(t, controllerZIPEntry{"flows/orders/parent.json", []byte(`{"versionedFlowCoordinates":{"bucketId":"orders","flowId":"parent"}}`)}), status: 422, code: "INVALID_FLOW_DEPENDENCIES"},
		{name: "archive size", archive: controllerZIP(t, controllerZIPEntry{"flows/orders/parent.json", []byte("{}")}), max: 10, status: 413, code: "ARCHIVE_LIMIT_EXCEEDED"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			max := tt.max
			if max == 0 {
				max = 1 << 20
			}
			body, contentType := batchMultipart(t, batchParts(tt.archive)...)
			failure := assertBatchError(t, batchCall(t, batchApp(t, importFixtures[1], nil, max), batchImportRoute, "service-token", contentType, body), tt.status, tt.code)
			if failure.EntryPath != tt.entryPath {
				t.Errorf("entryPath = %q, want %q", failure.EntryPath, tt.entryPath)
			}
			if tt.status == 413 && (failure.Limit != "archive_size" || failure.Max != max) {
				t.Errorf("incorrect limit details: %+v", failure)
			}
		})
	}
}

func TestBatchRejectsInvalidChildCoordinates(t *testing.T) {
	const path = "flows/orders/parent.json"
	archive := controllerZIP(t,
		controllerZIPEntry{"flows/orders/valid.json", []byte(`{}`)},
		controllerZIPEntry{path, []byte(`{"versionedFlowCoordinates":{"bucketId":"shared"}}`)},
	)
	body, contentType := batchMultipart(t, batchParts(archive)...)
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			response := batchCall(t, batchApp(t, f, nil, len(archive)), batchImportRoute, "service-token", contentType, body)
			got := assertBatchError(t, response, http.StatusBadRequest, "INVALID_REQUEST")
			want := batchErrorBody{Code: "INVALID_REQUEST", Message: "The flow contains missing or invalid child coordinates.", EntryPath: path}
			if got != want {
				t.Errorf("invalid coordinates response = %+v, want %+v", got, want)
			}
		})
	}
}

func TestBatchRejectsOversizedUncompressedFlow(t *testing.T) {
	const (
		limit = 1024
		path  = "flows/orders/oversized.json"
	)
	archive := controllerZIP(t,
		controllerZIPEntry{"flows/orders/valid.json", []byte(`{}`)},
		controllerZIPEntry{path, []byte("{}" + strings.Repeat(" ", limit-1))},
	)
	body, contentType := batchMultipart(t, batchParts(archive)...)
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			app := batchAppWithFlowLimit(t, f, nil, len(archive), limit)
			response := batchCall(t, app, batchImportRoute, "service-token", contentType, body)
			got := assertBatchError(t, response, http.StatusRequestEntityTooLarge, "ARCHIVE_LIMIT_EXCEEDED")
			want := batchErrorBody{
				Code: "ARCHIVE_LIMIT_EXCEEDED", Message: "The uncompressed flow entry exceeds the configured flow size limit.",
				EntryPath: path, Limit: "flow_size", Max: limit,
			}
			if got != want {
				t.Errorf("oversized flow response = %+v, want %+v", got, want)
			}
		})
	}
}

func assertBatchResult(t *testing.T, response *http.Response, f importFixture, status int, overall entity.BatchStatus, code string, results ...entity.BatchFlowStatus) entity.BatchImportResponse {
	t.Helper()
	var got entity.BatchImportResponse
	if err := json.NewDecoder(response.Body).Decode(&got); err != nil || response.StatusCode != status || got.Status != overall || got.Code != code || got.Provider != f.provider || got.Repository != f.repository || got.BranchName != importTarget || len(got.Results) != len(results) {
		t.Fatalf("response = HTTP %d, %s, %v; want HTTP %d, provider %q, repository %q, branch %q, status %q, code %q, flow statuses %v",
			response.StatusCode, jsonText(got), err, status, f.provider, f.repository, importTarget, overall, code, results)
	}
	for i, result := range got.Results {
		if result.Status != results[i] || result.Path == "" {
			t.Errorf("flow result = %s, want status %q and a nonempty path", jsonText(result), results[i])
		}
		if result.Status == entity.BatchFlowStatusCommitted || result.Status == entity.BatchFlowStatusUnchanged {
			if result.CommitSHA == "" || result.Error != nil {
				t.Errorf("successful flow result = %s, want a nonempty commitSha and no error", jsonText(result))
			}
		} else if result.CommitSHA != "" || result.Error == nil || result.Error.Code == "" {
			t.Errorf("failed flow result = %s, want a nonempty error code and no commitSha", jsonText(result))
		}
	}
	return got
}

func TestBatchImportResponses(t *testing.T) {
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			entry := controllerZIPEntry{"flows/orders/parent.json", []byte("{}")}
			archive := controllerZIP(t, entry)
			body, contentType := batchMultipart(t, batchParts(archive)...)
			t.Run("committed", func(t *testing.T) {
				steps := append(f.begin(), f.parent(importHead, "", "")...)
				steps = append(steps, f.head(importHead), f.write("{}", false, 201), f.head(importNext))
				got := assertBatchResult(t, batchCall(t, batchApp(t, f, steps, len(archive)), batchImportRoute, "service-token", contentType, body), f, 200, entity.BatchStatusSucceeded, "", entity.BatchFlowStatusCommitted)
				if got.Results[0].CommitSHA != importNext || got.Results[0].Path != importPath {
					t.Errorf("committed flow result = %s, want path %q and commitSha %q", jsonText(got.Results[0]), importPath, importNext)
				}
			})
			t.Run("unchanged", func(t *testing.T) {
				steps := append(f.begin(), f.parent(importHead, "{}", "blob")...)
				steps = append(steps, f.parentVersion(importHead, importHead)...)
				steps = append(steps, f.head(importHead))
				got := assertBatchResult(t, batchCall(t, batchApp(t, f, steps, len(archive)), batchImportRoute, "service-token", contentType, body), f, 200, entity.BatchStatusSucceeded, "", entity.BatchFlowStatusUnchanged)
				if got.Results[0].CommitSHA != importHead || got.Results[0].Path != importPath {
					t.Errorf("unchanged flow result = %s, want path %q and commitSha %q", jsonText(got.Results[0]), importPath, importHead)
				}
			})
			t.Run("failed", func(t *testing.T) {
				steps := append(f.begin(), f.parent(importHead, "", "tree")...)
				assertBatchResult(t, batchCall(t, batchApp(t, f, steps, len(archive)), batchImportRoute, "service-token", contentType, body), f, 422, entity.BatchStatusFailed, "BATCH_IMPORT_FAILED", entity.BatchFlowStatusFailed)
			})
			t.Run("partial", func(t *testing.T) {
				archive := controllerZIP(t, entry, controllerZIPEntry{"flows/shared/child.json", []byte("{}")})
				body, contentType := batchMultipart(t, batchParts(archive)...)
				steps := append(f.begin(), f.parent(importHead, "", "")...)
				steps = append(steps, f.head(importHead), f.write("{}", false, 201), f.head(importNext), f.head(importNext))
				steps = append(steps, f.read(f.repository, importNext, "shared", "child", "", "", "tree")...)
				assertBatchResult(t, batchCall(t, batchApp(t, f, steps, len(archive)), batchImportRoute, "service-token", contentType, body), f, 200, entity.BatchStatusPartiallySucceeded, "", entity.BatchFlowStatusCommitted, entity.BatchFlowStatusFailed)
			})
			t.Run("unknown", func(t *testing.T) {
				steps := append(f.begin(), f.parent(importHead, "", "")...)
				steps = append(steps, f.head(importHead), f.write("{}", false, 502), f.head(importHead))
				assertBatchResult(t, batchCall(t, batchApp(t, f, steps, len(archive)), batchImportRoute, "service-token", contentType, body), f, 502, entity.BatchStatusUnknown, "PROVIDER_ERROR", entity.BatchFlowStatusUnknown)
			})
			t.Run("branch changed", func(t *testing.T) {
				steps := append(f.begin(), f.parent(importHead, "", "")...)
				steps = append(steps, f.head(importHead), f.write("{}", false, 201), f.branchStep(f.repository, importTarget, "", 404))
				assertBatchResult(t, batchCall(t, batchApp(t, f, steps, len(archive)), batchImportRoute, "service-token", contentType, body), f, 409, entity.BatchStatusFailed, "TARGET_BRANCH_CHANGED", entity.BatchFlowStatusFailed)
			})
			t.Run("branch deleted between flows", func(t *testing.T) {
				archive := controllerZIP(t, entry, controllerZIPEntry{"flows/shared/child.json", []byte("{}")})
				body, contentType := batchMultipart(t, batchParts(archive)...)
				steps := append(f.begin(), f.parent(importHead, "", "")...)
				steps = append(steps, f.head(importHead), f.write("{}", false, 201), f.head(importNext), f.branchStep(f.repository, importTarget, "", 404))
				assertBatchResult(t, batchCall(t, batchApp(t, f, steps, len(archive)), batchImportRoute, "service-token", contentType, body), f, 409, entity.BatchStatusPartiallySucceeded, "TARGET_BRANCH_CHANGED", entity.BatchFlowStatusCommitted, entity.BatchFlowStatusSkipped)
			})
			t.Run("repository missing", func(t *testing.T) {
				steps := []importStep{f.repositoryStep(f.repository, 404)}
				assertBatchError(t, batchCall(t, batchApp(t, f, steps, len(archive)), batchImportRoute, "service-token", contentType, body), 404, "REPOSITORY_NOT_FOUND")
			})
			t.Run("Git token rejected", func(t *testing.T) {
				step := f.repositoryStep(f.repository, http.StatusUnauthorized)
				step.body = `{"message":"Unauthorized"}`
				response := batchCall(t, batchApp(t, f, []importStep{step}, len(archive)), batchImportRoute, "service-token", contentType, body)
				got := assertBatchError(t, response, http.StatusBadGateway, "PROVIDER_AUTHENTICATION_FAILED")
				want := batchErrorBody{Code: "PROVIDER_AUTHENTICATION_FAILED", Message: "The Git provider rejected the credentials while checking the repository. Ask the service operator to check GIT_TOKEN."}
				if got != want {
					t.Errorf("Git token rejection response = %+v, want %+v", got, want)
				}
			})
			t.Run("target branch missing", func(t *testing.T) {
				steps := []importStep{f.repositoryStep(f.repository, http.StatusOK), f.branchStep(f.repository, importTarget, "", http.StatusNotFound)}
				response := batchCall(t, batchApp(t, f, steps, len(archive)), batchImportRoute, "service-token", contentType, body)
				got := assertBatchError(t, response, http.StatusNotFound, "TARGET_BRANCH_NOT_FOUND")
				want := batchErrorBody{Code: "TARGET_BRANCH_NOT_FOUND", Message: "The target namespace branch could not be found."}
				if got != want {
					t.Errorf("missing branch response = %+v, want %+v", got, want)
				}
			})
		})
	}
}

func TestBatchImportsDependencyChainAndReusesVersions(t *testing.T) {
	const (
		leafPath       = "nifi/versioned-flows/shared/leaf.json"
		middlePath     = "nifi/versioned-flows/shared/middle.json"
		leaf           = `{"flowContents":{"name":"leaf"}}`
		middle         = `{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"leaf","branch":"old","version":"old-version"}}`
		parent         = `{"children":[{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"middle"}},{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"leaf"}}]}`
		previousMiddle = `{"flowContents":{"name":"old"}}`
	)
	storedLeaf := `{"flowContents":{"name":"leaf"},"snapshotMetadata":{"flowIdentifier":"leaf"}}`
	storedMiddle := fmt.Sprintf(`{"snapshotMetadata":{"flowIdentifier":"middle"},"versionedFlowCoordinates":{"branch":"nifi-dev","bucketId":"shared","flowId":"leaf","version":%q}}`, importNext)
	storedParent := fmt.Sprintf(`{"children":[{"versionedFlowCoordinates":{"branch":"nifi-dev","bucketId":"shared","flowId":"middle","version":%q}},{"versionedFlowCoordinates":{"branch":"nifi-dev","bucketId":"shared","flowId":"leaf","version":%q}}],"snapshotMetadata":{"flowIdentifier":"parent"}}`, importChild, importNext)
	archive := controllerZIP(t,
		controllerZIPEntry{"flows/orders/parent.json", []byte(parent)},
		controllerZIPEntry{"flows/shared/middle.json", []byte(middle)},
		controllerZIPEntry{"flows/shared/leaf.json", []byte(leaf)},
	)
	body, contentType := batchMultipart(t, batchParts(archive)...)
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			leafWrite := f.writeExpected(storedLeaf, "Import NiFi flow "+leafPath, false, 201)
			leafWrite.writePath = leafPath
			middleWrite := f.writeExpected(storedMiddle, "Import NiFi flow "+middlePath, true, 201)
			middleWrite.writePath = middlePath
			middleWrite.previousBlob = testBlobSHA(previousMiddle)
			middleWrite.previousCommit = importHead
			middleWrite.body = f.commitResponse(storedMiddle, importChild, importNext)
			if f.provider == "github" {
				leafWrite.path = f.base(f.repository) + "/contents/" + leafPath
				middleWrite.path = f.base(f.repository) + "/contents/" + middlePath
				middleWrite.status = 200
			}
			parentWrite := f.writeExpected(storedParent, "Import NiFi flow "+importPath, false, 201)
			parentWrite.body = f.commitResponse(storedParent, importChildTwo, importChild)
			steps := append(f.begin(), f.read(f.repository, importHead, "shared", "leaf", "", "", "")...)
			steps = append(steps, f.head(importHead), leafWrite, f.head(importNext), f.head(importNext))
			steps = append(steps, f.read(f.repository, importNext, "shared", "middle", previousMiddle, importHead, "blob")...)
			steps = append(steps, f.head(importNext), middleWrite, f.head(importChild), f.head(importChild), f.ancestor(importNext, importChild, true))
			steps = append(steps, f.parent(importChild, "", "")...)
			steps = append(steps, f.head(importChild), parentWrite, f.head(importChildTwo))

			// The same endpoint and repository receive the original ZIP again.
			steps = append(steps, f.repositoryStep(f.repository, 200), f.head(importChildTwo))
			steps = append(steps, f.read(f.repository, importChildTwo, "shared", "leaf", storedLeaf, importNext, "blob")...)
			steps = append(steps, f.fileVersion(importChildTwo, "shared", "leaf", importNext)...)
			steps = append(steps, f.head(importChildTwo), f.head(importChildTwo), f.ancestor(importNext, importChildTwo, true))
			steps = append(steps, f.read(f.repository, importChildTwo, "shared", "middle", storedMiddle, importChild, "blob")...)
			steps = append(steps, f.fileVersion(importChildTwo, "shared", "middle", importChild)...)
			steps = append(steps, f.head(importChildTwo), f.head(importChildTwo), f.ancestor(importChild, importChildTwo, true), f.ancestor(importNext, importChildTwo, true))
			steps = append(steps, f.parent(importChildTwo, storedParent, "blob")...)
			steps = append(steps, f.parentVersion(importChildTwo, importChildTwo)...)
			steps = append(steps, f.head(importChildTwo))
			app := batchApp(t, f, steps, len(archive))
			got := assertBatchResult(t, batchCall(t, app, batchImportRoute, "service-token", contentType, body), f, 200, entity.BatchStatusSucceeded, "", entity.BatchFlowStatusCommitted, entity.BatchFlowStatusCommitted, entity.BatchFlowStatusCommitted)
			want := []entity.BatchFlowResult{
				{Path: importPath, Status: entity.BatchFlowStatusCommitted, CommitSHA: importChildTwo},
				{Path: leafPath, Status: entity.BatchFlowStatusCommitted, CommitSHA: importNext},
				{Path: middlePath, Status: entity.BatchFlowStatusCommitted, CommitSHA: importChild},
			}
			if !reflect.DeepEqual(got.Results, want) {
				t.Errorf("first import results = %s, want %s", jsonText(got.Results), jsonText(want))
			}
			got = assertBatchResult(t, batchCall(t, app, batchImportRoute, "service-token", contentType, body), f, 200, entity.BatchStatusSucceeded, "", entity.BatchFlowStatusUnchanged, entity.BatchFlowStatusUnchanged, entity.BatchFlowStatusUnchanged)
			want = []entity.BatchFlowResult{
				{Path: importPath, Status: entity.BatchFlowStatusUnchanged, CommitSHA: importChildTwo},
				{Path: leafPath, Status: entity.BatchFlowStatusUnchanged, CommitSHA: importNext},
				{Path: middlePath, Status: entity.BatchFlowStatusUnchanged, CommitSHA: importChild},
			}
			if !reflect.DeepEqual(got.Results, want) {
				t.Errorf("repeated import results = %s, want %s", jsonText(got.Results), jsonText(want))
			}
		})
	}
}

func TestBatchChildFailureSkipsParentAndImportsIndependentFlow(t *testing.T) {
	const childPath = "nifi/versioned-flows/shared/child.json"
	archive := controllerZIP(t,
		controllerZIPEntry{"flows/orders/parent.json", []byte(`{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"child"}}`)},
		controllerZIPEntry{"flows/shared/child.json", []byte(`{}`)},
		controllerZIPEntry{"flows/standalone/independent.json", []byte(`{}`)},
	)
	body, contentType := batchMultipart(t, batchParts(archive)...)
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			const independentPath = "nifi/versioned-flows/standalone/independent.json"
			write := f.writeExpected(`{"snapshotMetadata":{"flowIdentifier":"independent"}}`, "Import NiFi flow "+independentPath, false, 201)
			write.writePath = independentPath
			if f.provider == "github" {
				write.path = f.base(f.repository) + "/contents/" + independentPath
			}
			steps := append(f.begin(), f.read(f.repository, importHead, "shared", "child", "", "", "tree")...)
			steps = append(steps, f.head(importHead))
			steps = append(steps, f.read(f.repository, importHead, "standalone", "independent", "", "", "")...)
			steps = append(steps, f.head(importHead), write, f.head(importNext))
			got := assertBatchResult(t, batchCall(t, batchApp(t, f, steps, len(archive)), batchImportRoute, "service-token", contentType, body), f, 200, entity.BatchStatusPartiallySucceeded, "", entity.BatchFlowStatusSkipped, entity.BatchFlowStatusFailed, entity.BatchFlowStatusCommitted)
			want := []entity.BatchFlowResult{
				{Path: importPath, Status: entity.BatchFlowStatusSkipped, Error: &entity.BatchFlowError{Code: "DEPENDENCY_NOT_IMPORTED", Message: "Required child flow " + childPath + " was not imported."}},
				{Path: childPath, Status: entity.BatchFlowStatusFailed, Error: &entity.BatchFlowError{Code: "TARGET_PATH_CONFLICT", Message: "The destination or an ancestor conflicts with an existing Git entry."}},
				{Path: independentPath, Status: entity.BatchFlowStatusCommitted, CommitSHA: importNext},
			}
			if !reflect.DeepEqual(got.Results, want) {
				t.Errorf("partial import results = %s, want %s", jsonText(got.Results), jsonText(want))
			}
		})
	}
}

func TestBatchStopsGitRequestsAfterRateLimitedWrite(t *testing.T) {
	const (
		childPath        = "nifi/versioned-flows/shared/child.json"
		lastPath         = "nifi/versioned-flows/standalone/last.json"
		rateLimitMessage = "The Git provider rate limit was exceeded. Retry after the limit resets."
	)
	archive := controllerZIP(t,
		controllerZIPEntry{"flows/orders/parent.json", []byte(`{}`)},
		controllerZIPEntry{"flows/shared/child.json", []byte(`{}`)},
		controllerZIPEntry{"flows/standalone/last.json", []byte(`{}`)},
	)
	body, contentType := batchMultipart(t, batchParts(archive)...)
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			write := f.writeExpected(`{"snapshotMetadata":{"flowIdentifier":"child"}}`, "Import NiFi flow "+childPath, false, 429)
			write.writePath = childPath
			write.body = `{"message":"Too Many Requests"}`
			write.headers = map[string]string{"Retry-After": "60"}
			if f.provider == "github" {
				write.path = f.base(f.repository) + "/contents/" + childPath
				write.status = 403
			}
			steps := append(f.begin(), f.parent(importHead, "", "")...)
			steps = append(steps, f.head(importHead), f.write("{}", false, 201), f.head(importNext), f.head(importNext))
			steps = append(steps, f.read(f.repository, importNext, "shared", "child", "", "", "")...)
			steps = append(steps, f.head(importNext), write)
			got := assertBatchResult(t, batchCall(t, batchApp(t, f, steps, len(archive)), batchImportRoute, "service-token", contentType, body), f, 200, entity.BatchStatusPartiallySucceeded, "", entity.BatchFlowStatusCommitted, entity.BatchFlowStatusFailed, entity.BatchFlowStatusSkipped)
			want := []entity.BatchFlowResult{
				{Path: importPath, Status: entity.BatchFlowStatusCommitted, CommitSHA: importNext},
				{Path: childPath, Status: entity.BatchFlowStatusFailed, Error: &entity.BatchFlowError{Code: "PROVIDER_ERROR", Message: rateLimitMessage}},
				{Path: lastPath, Status: entity.BatchFlowStatusSkipped, Error: &entity.BatchFlowError{Code: "PROVIDER_ERROR", Message: rateLimitMessage}},
			}
			if !reflect.DeepEqual(got.Results, want) {
				t.Errorf("rate-limited import results = %s, want %s", jsonText(got.Results), jsonText(want))
			}
		})
	}
}

func listenBatch(t testing.TB, app *fiber.App) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- app.Listener(listener) }()
	t.Cleanup(func() {
		if err := app.Shutdown(); err != nil {
			t.Error(err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return listener.Addr().String()
}

func rawBatchRequest(t *testing.T, address, path, headers string) *http.Response {
	t.Helper()
	conn, err := net.DialTimeout("tcp", address, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer service-token\r\nConnection: close\r\n%s", path, address, headers); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	return response
}

func TestBatchHTTPBodyLimits(t *testing.T) {
	const multipartOverhead = 64 << 10
	f := importFixtures[1]
	archive := controllerZIP(t, controllerZIPEntry{"flows/orders/parent.json", []byte("{}")}, controllerZIPEntry{"outside.txt", bytes.Repeat([]byte("x"), 11<<20)})
	max := len(archive)
	steps := append(f.begin(), f.parent(importHead, "", "")...)
	steps = append(steps, f.head(importHead), f.write("{}", false, 201), f.head(importNext))
	app := batchApp(t, f, steps, max)
	address := listenBatch(t, app)
	body, contentType := batchMultipart(t, batchParts(archive)...)
	body = append(body, bytes.Repeat([]byte("x"), max+multipartOverhead-len(body))...)
	req, err := http.NewRequest(http.MethodPost, "http://"+address+batchImportRoute, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer service-token")
	client := &http.Client{Timeout: 10 * time.Second}
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	assertBatchResult(t, response, f, 200, entity.BatchStatusSucceeded, "", entity.BatchFlowStatusCommitted)
	_ = response.Body.Close()
	client.CloseIdleConnections()
	for _, header := range []string{
		fmt.Sprintf("Content-Length: %d\r\n\r\n", max+multipartOverhead+1),
		fmt.Sprintf("Transfer-Encoding: chunked\r\n\r\n%x\r\n", max+multipartOverhead+1),
	} {
		response := rawBatchRequest(t, address, batchImportRoute, "Content-Type: "+contentType+"\r\n"+header)
		failure := assertBatchError(t, response, 413, "ARCHIVE_LIMIT_EXCEEDED")
		if failure.Max != max || failure.Limit != "archive_size" {
			t.Errorf("limit error = %+v, want archive_size, max %d", failure, max)
		}
	}
	response = rawBatchRequest(t, address, importURL, fmt.Sprintf("Content-Type: application/json\r\nContent-Length: %d\r\n\r\n", entity.MaxFlowSize+1))
	assertImportError(t, response, 413, "FLOW_FILE_LIMIT_EXCEEDED", nil)
	response = batchCall(t, app, "/api/v1/branches", "service-token", "application/json", bytes.Repeat([]byte("x"), maxBranchRequestSize+1))
	if response.StatusCode != 413 || !strings.HasPrefix(response.Header.Get("Content-Type"), "text/plain") {
		t.Errorf("branch limit response = %d %q", response.StatusCode, response.Header.Get("Content-Type"))
	}
}

func TestBatchRouteRequestConfig(t *testing.T) {
	app := batchApp(t, importFixtures[1], nil, 25<<20)
	for _, path := range []string{batchImportRoute, importURL, "/api/v1/branches"} {
		var header fasthttp.RequestHeader
		header.SetMethod(http.MethodPost)
		header.SetHost("localhost")
		header.SetRequestURI(path)
		got := app.Server().HeaderReceived(&header)
		var want fasthttp.RequestConfig
		if path == batchImportRoute {
			want = fasthttp.RequestConfig{ReadTimeout: batchReadTimeout, MaxRequestBodySize: (25 << 20) + (64 << 10)}
		}
		if got != want {
			t.Errorf("request config for %q = %+v, want %+v", path, got, want)
		}
	}
	const maxArchiveSize = math.MaxInt - (64 << 10)
	for _, max := range []int{1, maxArchiveSize} {
		app := fiber.New()
		if err := RegisterBatchRoutes(app, service.Flows{}, "service-token", testArchiveRoot, max, entity.DefaultBatchFlowSize); err != nil {
			t.Fatalf("RegisterBatchRoutes() with archive size %d = %v, want nil", max, err)
		}
		var header fasthttp.RequestHeader
		header.SetMethod(http.MethodPost)
		header.SetHost("localhost")
		header.SetRequestURI(batchImportRoute)
		if got := app.Server().HeaderReceived(&header).MaxRequestBodySize; got != max+(64<<10) {
			t.Errorf("request body limit for archive size %d = %d, want %d", max, got, max+(64<<10))
		}
	}
	for _, max := range []int{-1, 0, maxArchiveSize + 1, math.MaxInt} {
		if err := RegisterBatchRoutes(fiber.New(), service.Flows{}, "service-token", testArchiveRoot, max, entity.DefaultBatchFlowSize); err == nil {
			t.Errorf("RegisterBatchRoutes() with archive size %d = nil, want size validation error", max)
		}
	}
	for _, max := range []int{1, math.MaxInt - 1} {
		if err := RegisterBatchRoutes(fiber.New(), service.Flows{}, "service-token", testArchiveRoot, 25<<20, max); err != nil {
			t.Errorf("RegisterBatchRoutes() with flow size %d = %v, want nil", max, err)
		}
	}
	for _, max := range []int{-1, 0, math.MaxInt} {
		if err := RegisterBatchRoutes(fiber.New(), service.Flows{}, "service-token", testArchiveRoot, 25<<20, max); err == nil {
			t.Errorf("RegisterBatchRoutes() with flow size %d = nil, want size validation error", max)
		}
	}
}
