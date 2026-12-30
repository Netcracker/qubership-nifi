package service

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"reflect"
	"strings"
	"testing"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
)

func TestReadBatchArchiveSelectsFlows(t *testing.T) {
	const parentJSON = `{"flowContents":{"processGroups":[
		{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"child","branch":"old","storageLocation":"source"}},
		{"processGroups":[{"versionedFlowCoordinates":{"bucketId":"other","flowId":"external"}}]},
		{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"child"}},
		{"versionedFlowCoordinates":null}]},"number":9007199254740993}`
	type flowInfo struct {
		entryPath  string
		path       string
		childPaths []string
	}
	tests := []struct {
		name    string
		root    string
		entries []batchZIPEntry
		want    []flowInfo
	}{
		{
			name: "archive root with explicit and implicit bucket directories",
			root: "/",
			entries: []batchZIPEntry{
				{name: "orders/", mode: fs.ModeDir | 0755},
				{name: "orders/parent.json", content: parentJSON},
				{name: "shared/child.json", content: `{"flowContents":{}}`},
			},
			want: []flowInfo{
				{"orders/parent.json", "nifi/versioned-flows/orders/parent.json", []string{
					"nifi/versioned-flows/shared/child.json", "nifi/versioned-flows/other/external.json",
				}},
				{"shared/child.json", "nifi/versioned-flows/shared/child.json", nil},
			},
		},
		{
			name: "nested root skips files outside complete path components",
			root: "nifi/versioned-flows",
			entries: []batchZIPEntry{
				{name: "README.txt", content: "Not a JSON object"},
				{name: "nifi/versioned-flows/", mode: fs.ModeDir | 0755},
				{name: "nifi/versioned-flows/orders/parent.json", content: parentJSON},
				rawBatchZIPEntry("nifi/versioned-flows-old/orders/parent.json", "invalid contents", 0),
				{name: "nifi/versioned-flows/shared/child.json", content: `{"flowContents":{}}`},
			},
			want: []flowInfo{
				{"nifi/versioned-flows/orders/parent.json", "nifi/versioned-flows/orders/parent.json", []string{
					"nifi/versioned-flows/shared/child.json", "nifi/versioned-flows/other/external.json",
				}},
				{"nifi/versioned-flows/shared/child.json", "nifi/versioned-flows/shared/child.json", nil},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			archive := makeBatchZIP(t, tt.entries...)
			flows, err := readBatchArchive(t.Context(), archive, tt.root, len(archive), entity.DefaultBatchFlowSize)
			if err != nil {
				t.Fatalf("readBatchArchive(%q): %v", tt.root, err)
			}
			var got []flowInfo
			for _, flow := range flows {
				got = append(got, flowInfo{flow.entry.Name, flow.path, flow.childPaths})
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("readBatchArchive(%q) = %+v, want %+v", tt.root, got, tt.want)
			}
			if len(flows) == 0 {
				t.Fatal("expected parent flow to be available for rereading")
			}
			parent, err := readBatchFlow(t.Context(), flows[0].entry, entity.DefaultBatchFlowSize)
			if err != nil {
				t.Fatal(err)
			}
			if got := parent["number"]; got != json.Number("9007199254740993") {
				t.Errorf("readBatchFlow(parent)[number] = %#v, want json.Number(9007199254740993)", got)
			}
		})
	}
}

func TestReadBatchArchiveRejectsInvalidEntryPaths(t *testing.T) {
	t.Setenv("GODEBUG", "zipinsecurepath=0")
	tests := []struct {
		name string
		path string
		root string
	}{
		{"empty path", "", "/"},
		{"absolute path", "/bucket/flow.json", "/"},
		{"Windows absolute path", "C:/bucket/flow.json", "/"},
		{"Windows drive-relative path", "c:bucket/flow.json", "/"},
		{"backslash", `bucket\flow.json`, "/"},
		{"current directory", "bucket/./flow.json", "/"},
		{"parent directory outside root", "other/../flow.json", "target"},
		{"empty component", "bucket//flow.json", "/"},
		{"reserved Git directory", ".git/flow.json", "/"},
		{"control character", "bucket/\x00flow.json", "/"},
		{"invalid UTF-8", "bucket/\xff.json", "/"},
		{"no bucket directory", "flow.json", "/"},
		{"nested flow path", "bucket/group/flow.json", "/"},
		{"non-JSON file inside root", "target/README.txt", "target"},
		{"missing flow identifier", "bucket/.json", "/"},
		{"flow identifier with JSON suffix", "bucket/flow.json.json", "/"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			archive := makeBatchZIP(t, batchZIPEntry{name: tt.path, content: `{}`})
			flows, err := readBatchArchive(t.Context(), archive, tt.root, len(archive), entity.DefaultBatchFlowSize)
			assertArchiveEntryError(t, flows, err, entity.ErrInvalidArchive, tt.path)
		})
	}
}

func TestReadBatchArchiveRejectsDuplicateAndUnsupportedEntries(t *testing.T) {
	tests := []struct {
		name    string
		root    string
		entries []batchZIPEntry
		path    string
	}{
		{
			name: "duplicate flow path",
			root: "/",
			entries: []batchZIPEntry{
				{name: "bucket/flow.json", content: `{}`}, {name: "bucket/flow.json", content: `{"different":true}`},
			},
			path: "bucket/flow.json",
		},
		{
			name: "duplicate directory outside selected root",
			root: "target",
			entries: []batchZIPEntry{
				{name: "external/", mode: fs.ModeDir | 0755}, {name: "external/", mode: fs.ModeDir | 0755},
			},
			path: "external/",
		},
		{
			name: "file and directory with same path",
			root: "/",
			entries: []batchZIPEntry{
				{name: "bucket/flow.json", content: `{}`}, {name: "bucket/flow.json/", mode: fs.ModeDir | 0755},
			},
			path: "bucket/flow.json/",
		},
		{
			name: "symbolic link",
			root: "/",
			entries: []batchZIPEntry{
				{name: "bucket/link.json", content: "flow.json", mode: fs.ModeSymlink | 0777},
			},
			path: "bucket/link.json",
		},
		{
			name:    "named pipe",
			root:    "/",
			entries: []batchZIPEntry{{name: "bucket/pipe.json", mode: fs.ModeNamedPipe | 0600}},
			path:    "bucket/pipe.json",
		},
		{
			name: "nonempty directory",
			root: "/",
			entries: []batchZIPEntry{{name: "bucket/", raw: &zip.FileHeader{
				Method: zip.Store, CompressedSize64: 1, UncompressedSize64: 1, CRC32: crc32.ChecksumIEEE([]byte("x")),
			}}},
			path: "bucket/",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			archive := makeBatchZIP(t, tt.entries...)
			flows, err := readBatchArchive(t.Context(), archive, tt.root, len(archive), entity.DefaultBatchFlowSize)
			assertArchiveEntryError(t, flows, err, entity.ErrInvalidArchive, tt.path)
		})
	}
}

func TestReadBatchArchiveAcceptsStoredAndDeflatedDirectories(t *testing.T) {
	const path = "bucket/"
	for _, tt := range []struct {
		name  string
		entry batchZIPEntry
	}{
		{"stored empty directory", rawBatchZIPEntry(path, "", 0)},
		{"deflated empty directory", deflatedDirectoryEntry(t, path, "")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			archive := makeDirectoryArchive(t, tt.entry)
			flows, err := readBatchArchive(t.Context(), archive, "/", len(archive), entity.DefaultBatchFlowSize)
			const wantPath = "nifi/versioned-flows/bucket/flow.json"
			if err != nil || len(flows) != 1 || flows[0].path != wantPath {
				t.Errorf("readBatchArchive() = %v, %v; want one flow at %q, nil", flows, err, wantPath)
			}
		})
	}
}

func TestReadBatchArchiveRejectsInvalidDirectories(t *testing.T) {
	const path = "bucket/"
	encrypted := rawBatchZIPEntry(path, "", 0)
	encrypted.raw.Flags |= 1
	unsupported := rawBatchZIPEntry(path, "", 0)
	unsupported.raw.Method = 99
	storedData := rawBatchZIPEntry(path, "x", 0)
	storedData.raw.UncompressedSize64 = 0
	corruptDeflate := rawBatchZIPEntry(path, "\x00", 0)
	corruptDeflate.raw.Method = zip.Deflate
	corruptDeflate.raw.UncompressedSize64 = 0
	trailingDeflate := deflatedDirectoryEntry(t, path, "")
	trailingDeflate.content += "x"
	trailingDeflate.raw.CompressedSize64++
	for _, tt := range []struct {
		name  string
		entry batchZIPEntry
	}{
		{"encrypted directory", encrypted},
		{"unsupported compression", unsupported},
		{"nonzero CRC", rawBatchZIPEntry(path, "", 1)},
		{"stored data with zero declared size", storedData},
		{"invalid deflate stream", corruptDeflate},
		{"deflated data with zero declared size", deflatedDirectoryEntry(t, path, "x")},
		{"trailing bytes after empty deflate stream", trailingDeflate},
	} {
		t.Run(tt.name, func(t *testing.T) {
			archive := makeDirectoryArchive(t, tt.entry)
			flows, err := readBatchArchive(t.Context(), archive, "/", len(archive), entity.DefaultBatchFlowSize)
			assertArchiveEntryError(t, flows, err, entity.ErrInvalidArchive, path)
		})
	}
}

func TestReadBatchArchiveRejectsCorruptDirectoryLocalHeader(t *testing.T) {
	const path = "bucket/"
	for _, tt := range []struct {
		name   string
		damage func([]byte)
	}{
		{"invalid local header signature", func(archive []byte) { archive[0] = 0 }},
		{"local filename extends beyond archive", func(archive []byte) { binary.LittleEndian.PutUint16(archive[26:28], 0xffff) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			archive := makeBatchZIP(t, rawBatchZIPEntry(path, "", 0), batchZIPEntry{name: "bucket/flow.json", content: `{}`})
			tt.damage(archive)
			flows, err := readBatchArchive(t.Context(), archive, "/", len(archive), entity.DefaultBatchFlowSize)
			assertArchiveEntryError(t, flows, err, entity.ErrInvalidArchive, path)
		})
	}
}

func deflatedDirectoryEntry(t *testing.T, path, content string) batchZIPEntry {
	t.Helper()
	var data bytes.Buffer
	writer, err := flate.NewWriter(&data, flate.DefaultCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(writer, content); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	entry := rawBatchZIPEntry(path, data.String(), 0)
	entry.raw.Method = zip.Deflate
	entry.raw.UncompressedSize64 = 0
	return entry
}

func makeDirectoryArchive(t *testing.T, entry batchZIPEntry) []byte {
	t.Helper()
	// Go's ZIP writer forbids writing raw data to directory names. Write the
	// same-length placeholder name and restore it in both ZIP headers.
	name := entry.name
	entry.name = strings.TrimSuffix(name, "/") + "!"
	archive := makeBatchZIP(t, entry, batchZIPEntry{name: "bucket/flow.json", content: `{}`})
	if got := bytes.Count(archive, []byte(entry.name)); got != 2 {
		t.Fatalf("ZIP placeholder %q occurs %d times, want 2 header names", entry.name, got)
	}
	return bytes.ReplaceAll(archive, []byte(entry.name), []byte(name))
}

func TestReadBatchArchiveRejectsInvalidFlowContent(t *testing.T) {
	const path = "bucket/invalid.json"
	tests := []struct {
		name    string
		content string
		cause   error
	}{
		{"empty file", "", entity.ErrInvalidFlowFile},
		{"malformed JSON", `{"flow":`, entity.ErrInvalidFlowFile},
		{"JSON array", `[]`, entity.ErrInvalidFlowFile},
		{"JSON null", `null`, entity.ErrInvalidFlowFile},
		{"multiple JSON objects", `{} {}`, entity.ErrInvalidFlowFile},
		{"invalid UTF-8", "{\"flow\":\"\xff\"}", entity.ErrInvalidFlowFile},
		{"non-object coordinates", `{"versionedFlowCoordinates":[]}`, entity.ErrInvalidCoordinates},
		{"missing child identifier", `{"processGroups":[{"versionedFlowCoordinates":{"bucketId":"shared"}}]}`, entity.ErrInvalidCoordinates},
		{"invalid bucket identifier", `{"versionedFlowCoordinates":{"bucketId":"../other","flowId":"child"}}`, entity.ErrInvalidCoordinates},
		{"invalid child branch", `{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"child","branch":"refs/heads/main"}}`, entity.ErrInvalidCoordinates},
		{"invalid storage location", `{"versionedFlowCoordinates":{"bucketId":"shared","flowId":"child","storageLocation":false}}`, entity.ErrInvalidCoordinates},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			archive := makeBatchZIP(t, batchZIPEntry{name: "bucket/valid.json", content: `{}`}, batchZIPEntry{name: path, content: tt.content})
			flows, err := readBatchArchive(t.Context(), archive, "/", len(archive), entity.DefaultBatchFlowSize)
			assertArchiveEntryError(t, flows, err, tt.cause, path)
		})
	}
}

func TestReadBatchArchiveRejectsCorruptEntries(t *testing.T) {
	const path = "bucket/damaged.json"
	checksum := crc32.ChecksumIEEE([]byte(`{}`))
	badMethod := rawBatchZIPEntry(path, `{}`, checksum)
	badMethod.raw.Method = 99
	badSize := rawBatchZIPEntry(path, `{}`, checksum)
	badSize.raw.UncompressedSize64++
	encrypted := rawBatchZIPEntry(path, `{}`, checksum)
	encrypted.raw.Flags |= 1
	tests := []struct {
		name  string
		entry batchZIPEntry
	}{
		{"nonzero CRC mismatch", rawBatchZIPEntry(path, `{}`, checksum^1)},
		{"zero CRC mismatch", rawBatchZIPEntry(path, `{}`, 0)},
		{"unsupported compression", badMethod},
		{"incorrect uncompressed size", badSize},
		{"encrypted regular file", encrypted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			archive := makeBatchZIP(t, tt.entry)
			flows, err := readBatchArchive(t.Context(), archive, "/", len(archive), entity.DefaultBatchFlowSize)
			assertArchiveEntryError(t, flows, err, entity.ErrInvalidArchive, path)
		})
	}
}

func TestReadBatchArchiveRejectsInvalidOrEmptyArchive(t *testing.T) {
	valid := makeBatchZIP(t, batchZIPEntry{name: "bucket/flow.json", content: `{}`})
	tests := []struct {
		name    string
		archive []byte
		root    string
	}{
		{"empty body", nil, "/"},
		{"invalid ZIP", []byte("not a ZIP"), "/"},
		{"truncated ZIP", valid[:len(valid)-1], "/"},
		{"no entries", makeBatchZIP(t), "/"},
		{"only directories", makeBatchZIP(t, batchZIPEntry{name: "bucket/", mode: fs.ModeDir | 0755}), "/"},
		{"no files under selected root", valid, "nifi/versioned-flows"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			flows, err := readBatchArchive(t.Context(), tt.archive, tt.root, 25<<20, entity.DefaultBatchFlowSize)
			var failure *entity.BatchArchiveError
			if flows != nil || !errors.Is(err, entity.ErrInvalidArchive) || !errors.As(err, &failure) {
				t.Fatalf("readBatchArchive(%q) = %v, %v; want nil, invalid archive error", tt.root, flows, err)
			}
			if failure.EntryPath != nil {
				t.Errorf("archive error entry path = %q, want nil", *failure.EntryPath)
			}
		})
	}
}

func TestReadBatchArchiveSizeLimit(t *testing.T) {
	archive := makeBatchZIP(t, batchZIPEntry{name: "bucket/flow.json", content: `{}`})
	flows, err := readBatchArchive(t.Context(), archive, "/", len(archive), entity.DefaultBatchFlowSize)
	if err != nil || len(flows) != 1 {
		t.Fatalf("readBatchArchive() at size limit = %v, %v; want one flow, nil", flows, err)
	}
	maxSize := len(archive) - 1
	flows, err = readBatchArchive(t.Context(), archive, "/", maxSize, entity.DefaultBatchFlowSize)
	var failure *entity.BatchArchiveError
	if flows != nil || !errors.Is(err, entity.ErrArchiveLimitExceeded) || !errors.As(err, &failure) {
		t.Fatalf("readBatchArchive() above size limit = %v, %v; want nil, archive limit error", flows, err)
	}
	if failure.Limit != "archive_size" || failure.Max != maxSize || failure.EntryPath != nil {
		t.Errorf("archive limit error = %+v, want archive_size, max %d, no entry path", failure, maxSize)
	}
}

func TestReadBatchArchiveAcceptsFlowsAtUncompressedSizeLimit(t *testing.T) {
	const limit = 1024
	content := "{}" + strings.Repeat(" ", limit-2)
	archive := makeBatchZIP(t,
		batchZIPEntry{name: "flows/bucket/deflated.json", content: content},
		rawBatchZIPEntry("flows/bucket/stored.json", content, crc32.ChecksumIEEE([]byte(content))),
		batchZIPEntry{name: "outside.txt", content: content + " "},
	)
	flows, err := readBatchArchive(t.Context(), archive, "flows", len(archive), limit)
	if err != nil || len(flows) != 2 {
		t.Fatalf("readBatchArchive() = %d flows, %v; want 2 flows, nil", len(flows), err)
	}
	for _, flow := range flows {
		data, err := readArchiveEntry(t.Context(), flow.entry, limit)
		if err != nil || string(data) != content {
			t.Errorf("readArchiveEntry(%q) = %q, %v; want %q, nil", flow.entry.Name, data, err, content)
		}
	}
}

func TestReadBatchArchiveRejectsOversizedFlow(t *testing.T) {
	const (
		limit = 1024
		path  = "bucket/oversized.json"
	)
	content := "{}" + strings.Repeat(" ", limit-1)
	for _, tt := range []struct {
		name  string
		entry batchZIPEntry
	}{
		{"deflated", batchZIPEntry{name: path, content: content}},
		{"stored", rawBatchZIPEntry(path, content, crc32.ChecksumIEEE([]byte(content)))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			archive := makeBatchZIP(t, batchZIPEntry{name: "bucket/valid.json", content: `{}`}, tt.entry)
			flows, err := readBatchArchive(t.Context(), archive, "/", len(archive), limit)
			assertArchiveEntryError(t, flows, err, entity.ErrArchiveLimitExceeded, path)
			var failure *entity.BatchArchiveError
			if !errors.As(err, &failure) {
				t.Fatalf("readBatchArchive() error = %v, want BatchArchiveError", err)
			}
			if failure.Limit != "flow_size" || failure.Max != limit {
				t.Errorf("archive error limit = %q, max = %d; want flow_size, %d", failure.Limit, failure.Max, limit)
			}
		})
	}
}

func TestReadBatchArchiveRejectsFlowAboveDefaultSizeLimit(t *testing.T) {
	const (
		limit = 64 << 20
		path  = "bucket/oversized.json"
	)
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	entry, err := writer.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(entry, `{}`); err != nil {
		t.Fatal(err)
	}
	chunk := strings.Repeat(" ", 1<<20)
	for remaining := limit - 1; remaining > 0; {
		size := min(remaining, len(chunk))
		if _, err := io.WriteString(entry, chunk[:size]); err != nil {
			t.Fatal(err)
		}
		remaining -= size
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if archive.Len() > 25<<20 {
		t.Fatalf("ZIP size = %d bytes, want at most 25 MiB", archive.Len())
	}
	flows, err := readBatchArchive(t.Context(), archive.Bytes(), "/", 25<<20, entity.DefaultBatchFlowSize)
	assertArchiveEntryError(t, flows, err, entity.ErrArchiveLimitExceeded, path)
	var failure *entity.BatchArchiveError
	if !errors.As(err, &failure) || failure.Limit != "flow_size" || failure.Max != limit {
		t.Errorf("flow size limit error = %+v, want flow_size with max %d", failure, limit)
	}
}

func TestReadBatchArchiveRejectsUnderreportedFlowSize(t *testing.T) {
	const (
		limit = 1024
		path  = "bucket/oversized.json"
	)
	content := "{}" + strings.Repeat(" ", limit-1)
	entry := rawBatchZIPEntry(path, content, crc32.ChecksumIEEE([]byte(content)))
	entry.raw.UncompressedSize64 = limit
	archive := makeBatchZIP(t, entry)
	flows, err := readBatchArchive(t.Context(), archive, "/", len(archive), limit)
	assertArchiveEntryError(t, flows, err, entity.ErrInvalidArchive, path)
}

func TestReadBatchArchiveAcceptsManyFlowsWithinPerFlowLimit(t *testing.T) {
	entries := make([]batchZIPEntry, 501)
	for i := range entries {
		entries[i] = batchZIPEntry{name: fmt.Sprintf("bucket/flow-%d.json", i), content: `{}`}
	}
	largeJSON := `{"flowContents":"` + strings.Repeat("x", 10<<20) + `"}`
	for i := range entries[:21] {
		entries[i].content = largeJSON
	}
	archive := makeBatchZIP(t, entries...)
	flows, err := readBatchArchive(t.Context(), archive, "/", 25<<20, entity.DefaultBatchFlowSize)
	if err != nil || len(flows) != 501 {
		t.Fatalf("readBatchArchive() = %d flows, %v; want 501 flows, nil", len(flows), err)
	}
}

func TestReadBatchArchiveStopsOnCancellation(t *testing.T) {
	archive := makeBatchZIP(t, batchZIPEntry{name: "bucket/flow.json", content: `{}`})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	flows, err := readBatchArchive(ctx, archive, "/", len(archive), entity.DefaultBatchFlowSize)
	if flows != nil || !errors.Is(err, context.Canceled) {
		t.Errorf("readBatchArchive() with canceled context = %v, %v; want nil, context.Canceled", flows, err)
	}
}

func assertArchiveEntryError(t *testing.T, flows []batchFlow, err, cause error, path string) {
	t.Helper()
	var failure *entity.BatchArchiveError
	if flows != nil || !errors.Is(err, cause) || !errors.As(err, &failure) {
		t.Fatalf("readBatchArchive() = %v, %v; want nil, %v for entry %q", flows, err, cause, path)
	}
	if failure.EntryPath == nil {
		t.Fatalf("archive entry error has no entry path, want %q", path)
	}
	if got := *failure.EntryPath; got != path {
		t.Errorf("archive error entry path = %q, want %q", got, path)
	}
}

type batchZIPEntry struct {
	name    string
	content string
	mode    fs.FileMode
	raw     *zip.FileHeader
}

func makeBatchZIP(t testing.TB, entries ...batchZIPEntry) []byte {
	t.Helper()
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	for _, entry := range entries {
		header := zip.FileHeader{Name: entry.name, Method: zip.Deflate}
		if entry.mode != 0 {
			header.SetMode(entry.mode)
		}
		var file io.Writer
		var err error
		if entry.raw != nil {
			header = *entry.raw
			header.Name = entry.name
			file, err = writer.CreateRaw(&header)
		} else {
			file, err = writer.CreateHeader(&header)
		}
		if err != nil {
			t.Fatalf("create ZIP entry %q: %v", entry.name, err)
		}
		if entry.content != "" {
			if _, err := io.WriteString(file, entry.content); err != nil {
				t.Fatalf("write ZIP entry %q: %v", entry.name, err)
			}
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("finish ZIP: %v", err)
	}
	return archive.Bytes()
}

func rawBatchZIPEntry(name, content string, checksum uint32) batchZIPEntry {
	return batchZIPEntry{
		name: name, content: content,
		raw: &zip.FileHeader{
			Method: zip.Store, CRC32: checksum,
			CompressedSize64: uint64(len(content)), UncompressedSize64: uint64(len(content)),
		},
	}
}
