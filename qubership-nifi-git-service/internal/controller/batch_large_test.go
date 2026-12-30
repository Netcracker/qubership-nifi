package controller

import (
	"archive/zip"
	"bufio"
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
)

func TestBatchAndSingleImportReadLargeStoredFlow(t *testing.T) {
	const (
		contentMiB   = 49
		archiveLimit = 25 << 20
		prefix       = `{"flowContents":"`
		inputSuffix  = `"}`
		storedSuffix = `","snapshotMetadata":{"flowIdentifier":"parent"}}`
		storedSize   = (contentMiB << 20) + len(prefix) + len(storedSuffix)
	)
	chunk := strings.Repeat("x", 1<<20)
	flowReader := func(suffix string) io.Reader {
		parts := []io.Reader{strings.NewReader(prefix)}
		for range contentMiB {
			parts = append(parts, strings.NewReader(chunk))
		}
		parts = append(parts, strings.NewReader(suffix))
		return io.MultiReader(parts...)
	}
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	entry, err := writer.Create("flows/orders/parent.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(entry, flowReader(inputSuffix)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	archive := data.Bytes()
	if len(archive) > archiveLimit || base64.StdEncoding.EncodedLen(storedSize) <= 64<<20 {
		t.Fatalf("ZIP size = %d, encoded flow size = %d; want ZIP below 25 MiB and encoded flow above 64 MiB", len(archive), base64.StdEncoding.EncodedLen(storedSize))
	}
	hash := sha1.New()
	if _, err := fmt.Fprintf(hash, "blob %d\x00", storedSize); err != nil {
		t.Fatalf("write Git blob header: %v", err)
	}
	if size, err := io.Copy(hash, flowReader(storedSuffix)); err != nil || size != int64(storedSize) {
		t.Fatalf("stored flow = %d bytes, %v; want %d bytes, nil", size, err, storedSize)
	}
	blob := fmt.Sprintf("%x", hash.Sum(nil))
	body, contentType := batchMultipart(t, batchParts(archive)...)

	streamFile := func(header string) func(io.Writer) error {
		return func(w io.Writer) error {
			buffer := bufio.NewWriterSize(w, 64<<10)
			if _, err := io.WriteString(buffer, header); err != nil {
				return err
			}
			encoder := base64.NewEncoder(base64.StdEncoding, buffer)
			if _, err := io.Copy(encoder, flowReader(storedSuffix)); err != nil {
				_ = encoder.Close()
				return err
			}
			if err := encoder.Close(); err != nil {
				return err
			}
			if _, err := io.WriteString(buffer, `"}`); err != nil {
				return err
			}
			return buffer.Flush()
		}
	}
	for _, f := range importFixtures {
		t.Run(f.provider, func(t *testing.T) {
			steps := append(f.begin(), f.parent(importHead, "", "")...)
			write := f.write("{}", false, http.StatusCreated)
			write.writeJSON = ""
			write.writeSize = storedSize
			write.writeBlobSHA = blob
			if f.provider == "github" {
				write.body = fmt.Sprintf(`{"content":{"sha":%q},"commit":{"sha":%q,"parents":[{"sha":%q}]}}`, blob, importNext, importHead)
			}
			steps = append(steps, f.head(importHead), write, f.head(importNext))
			steps = append(steps, f.repositoryStep(f.repository, http.StatusOK), f.head(importNext))
			reads := f.parent(importNext, "{}", "blob")
			if f.provider == "github" {
				reads[0].body = fmt.Sprintf(`{"type":"file","path":%q,"sha":%q,"size":%d,"encoding":"none","content":""}`, importPath, blob, storedSize)
				reads[1].body = fmt.Sprintf(`{"type":"dir","entries":[{"type":"file","path":%q,"sha":%q}]}`, importPath, blob)
				reads = append(reads, importStep{
					method: http.MethodGet, path: f.base(f.repository) + "/git/blobs/" + blob, status: http.StatusOK,
					streamBody: streamFile(fmt.Sprintf(`{"sha":%q,"size":%d,"encoding":"base64","content":"`, blob, storedSize)),
				})
			} else {
				reads[0].body = ""
				reads[0].streamBody = streamFile(fmt.Sprintf(`{"file_path":%q,"blob_id":%q,"commit_id":%q,"last_commit_id":%q,"encoding":"base64","content":"`, importPath, blob, importNext, importNext))
				reads[1].body = gitlabTreeEntry(importPath, "parent.json", "blob", "100644", blob)
			}
			steps = append(steps, reads...)
			steps = append(steps, f.parentVersion(importNext, importNext)...)
			steps = append(steps, f.head(importNext))
			const smallFlow = `{"flowContents":"small"}`
			steps = append(steps, f.repositoryStep(f.repository, http.StatusOK), f.head(importNext))
			steps = append(steps, reads...)
			update := f.write(smallFlow, true, http.StatusOK)
			update.previousBlob = blob
			update.previousCommit = importNext
			update.body = f.commitResponse(update.writeJSON, importChild, importNext)
			steps = append(steps, f.head(importNext), update, f.head(importChild))
			app := batchApp(t, f, steps, archiveLimit)
			first := assertBatchResult(t, batchCall(t, app, batchImportRoute, "service-token", contentType, body), f, http.StatusOK, entity.BatchStatusSucceeded, "", entity.BatchFlowStatusCommitted)
			wantFirst := entity.BatchFlowResult{Path: importPath, Status: entity.BatchFlowStatusCommitted, CommitSHA: importNext}
			if first.Results[0] != wantFirst {
				t.Errorf("first import result = %s, want %s", jsonText(first.Results[0]), jsonText(wantFirst))
			}
			repeated := assertBatchResult(t, batchCall(t, app, batchImportRoute, "service-token", contentType, body), f, http.StatusOK, entity.BatchStatusSucceeded, "", entity.BatchFlowStatusUnchanged)
			wantRepeated := entity.BatchFlowResult{Path: importPath, Status: entity.BatchFlowStatusUnchanged, CommitSHA: importNext}
			if repeated.Results[0] != wantRepeated {
				t.Errorf("repeated import result = %s, want %s", jsonText(repeated.Results[0]), jsonText(wantRepeated))
			}
			f.assertSuccess(t, performImport(t, app, smallFlow), importChild, true)
		})
	}
}
