package service

import (
	"archive/zip"
	"bufio"
	"bytes"
	"compress/flate"
	"context"
	"errors"
	"hash/crc32"
	"io"
	"io/fs"
	"strings"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
)

type batchFlow struct {
	path       string
	entry      *zip.File
	childPaths []string
}

// readBatchArchive validates the archive and collects flow destinations and child references.
// The returned entries refer to the supplied archive, which must remain unchanged during import.
func readBatchArchive(ctx context.Context, archive []byte, root string, maxArchiveSize, maxFlowSize int) ([]batchFlow, error) {
	if len(archive) > maxArchiveSize {
		return nil, &entity.BatchArchiveError{
			Cause: entity.ErrArchiveLimitExceeded, Message: "The uploaded ZIP exceeds the configured archive size limit.",
			Limit: "archive_size", Max: maxArchiveSize,
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	// Check paths independently of the platform and report the original invalid entry name.
	if err != nil && !errors.Is(err, zip.ErrInsecurePath) {
		return nil, &entity.BatchArchiveError{Cause: entity.ErrInvalidArchive, Message: "The ZIP archive could not be read."}
	}

	var flows []batchFlow
	seen := make(map[string]struct{})
	for _, entry := range reader.File {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := strings.TrimSuffix(entry.Name, "/")
		if !entity.ValidArchivePath(name) {
			return nil, archiveEntryError(entry.Name, entity.ErrInvalidArchive, "The ZIP entry path must be a safe relative path.")
		}
		if _, present := seen[name]; present {
			return nil, archiveEntryError(entry.Name, entity.ErrInvalidArchive, "The ZIP contains a duplicate entry path.")
		}
		seen[name] = struct{}{}

		mode := entry.Mode()
		if mode.Type() == fs.ModeDir {
			if err := validateArchiveDirectory(ctx, archive, entry); err != nil {
				return nil, err
			}
			continue
		}
		if !mode.IsRegular() {
			return nil, archiveEntryError(entry.Name, entity.ErrInvalidArchive, "The ZIP entry must be a regular file or empty directory.")
		}
		relative := entry.Name
		if root != "/" {
			var inside bool
			relative, inside = strings.CutPrefix(relative, root+"/")
			if !inside {
				continue
			}
		}
		bucket, filename, hasBucket := strings.Cut(relative, "/")
		flow, hasJSONSuffix := strings.CutSuffix(filename, ".json")
		if !hasBucket || !hasJSONSuffix || !entity.ValidFlowSegment(bucket) || !entity.ValidFlowName(flow) {
			return nil, archiveEntryError(entry.Name, entity.ErrInvalidArchive, "The flow path must be <bucketId>/<flowId>.json relative to the archive root.")
		}
		flows = append(flows, batchFlow{path: entity.FlowPath(bucket, flow), entry: entry})
	}
	if len(flows) == 0 {
		return nil, &entity.BatchArchiveError{Cause: entity.ErrInvalidArchive, Message: "The ZIP archive contains no flow files under the archive root."}
	}

	for i := range flows {
		flow, err := readBatchFlow(ctx, flows[i].entry, maxFlowSize)
		if err != nil {
			return nil, err
		}
		seenChildren := make(map[string]struct{})
		if err := visitCoordinates(flow, func(fields map[string]any) error {
			child, err := parseCoordinates(fields)
			if err != nil {
				return err
			}
			if _, present := seenChildren[child.path]; !present {
				seenChildren[child.path] = struct{}{}
				flows[i].childPaths = append(flows[i].childPaths, child.path)
			}
			return nil
		}); err != nil {
			return nil, archiveEntryError(flows[i].entry.Name, err, "The flow contains missing or invalid child coordinates.")
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	return flows, nil
}

func validateArchiveDirectory(ctx context.Context, archive []byte, entry *zip.File) error {
	if entry.Flags&1 != 0 {
		return archiveEntryError(entry.Name, entity.ErrInvalidArchive, "Encrypted ZIP entries are unsupported.")
	}
	if entry.UncompressedSize64 != 0 || entry.CRC32 != 0 {
		return archiveEntryError(entry.Name, entity.ErrInvalidArchive, "The ZIP directory entry must be empty.")
	}
	offset, err := entry.DataOffset()
	if err != nil || offset < 0 || offset > int64(len(archive)) || entry.CompressedSize64 > uint64(int64(len(archive))-offset) {
		return archiveEntryError(entry.Name, entity.ErrInvalidArchive, "The ZIP directory entry header or data is invalid.")
	}
	switch entry.Method {
	case zip.Store:
		if entry.CompressedSize64 != 0 {
			return archiveEntryError(entry.Name, entity.ErrInvalidArchive, "The ZIP directory entry must be empty.")
		}
	case zip.Deflate:
		// archive/zip treats directory entries as empty without decoding their compressed data.
		// Read at most one decompressed byte to detect hidden data without expanding the entry.
		data := archive[offset : offset+int64(entry.CompressedSize64)]
		compressed := bufio.NewReader(archiveEntryReader{ctx: ctx, reader: bytes.NewReader(data)})
		reader := flate.NewReader(compressed)
		var firstByte [1]byte
		n, readErr := io.ReadFull(reader, firstByte[:])
		closeErr := reader.Close()
		if err := ctx.Err(); err != nil {
			return err
		}
		if n != 0 {
			return archiveEntryError(entry.Name, entity.ErrInvalidArchive, "The ZIP directory entry must be empty.")
		}
		if readErr != io.EOF || closeErr != nil {
			return archiveEntryError(entry.Name, entity.ErrInvalidArchive, "The ZIP directory entry contains invalid compressed data.")
		}
		_, trailingErr := compressed.Peek(1)
		if err := ctx.Err(); err != nil {
			return err
		}
		if trailingErr != io.EOF {
			return archiveEntryError(entry.Name, entity.ErrInvalidArchive, "The ZIP directory entry contains invalid compressed data.")
		}
	default:
		return archiveEntryError(entry.Name, entity.ErrInvalidArchive, "The ZIP directory entry uses an unsupported compression method.")
	}
	return nil
}

func readBatchFlow(ctx context.Context, entry *zip.File, maxFlowSize int) (map[string]any, error) {
	data, err := readArchiveEntry(ctx, entry, maxFlowSize)
	if err != nil {
		return nil, err
	}
	flow, err := entity.DecodeFlow(data)
	if err != nil {
		return nil, archiveEntryError(entry.Name, err, "The ZIP entry must contain a valid JSON object.")
	}
	return flow, nil
}

func readArchiveEntry(ctx context.Context, entry *zip.File, maxFlowSize int) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if entry.Flags&1 != 0 { // ZIP flag bit zero indicates encryption.
		return nil, archiveEntryError(entry.Name, entity.ErrInvalidArchive, "Encrypted ZIP entries are unsupported.")
	}
	if entry.UncompressedSize64 > uint64(maxFlowSize) {
		return nil, flowSizeLimitError(entry.Name, maxFlowSize)
	}
	reader, err := entry.Open()
	if err != nil {
		return nil, archiveEntryError(entry.Name, entity.ErrInvalidArchive, "The ZIP entry could not be opened.")
	}
	// The ZIP header can misstate the size. Bound the decompressed stream independently.
	data, readErr := io.ReadAll(io.LimitReader(archiveEntryReader{ctx: ctx, reader: reader}, int64(maxFlowSize)+1))
	closeErr := reader.Close()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(data) > maxFlowSize {
		return nil, flowSizeLimitError(entry.Name, maxFlowSize)
	}
	if readErr != nil || closeErr != nil {
		return nil, archiveEntryError(entry.Name, entity.ErrInvalidArchive, "The ZIP entry could not be read or its integrity verified.")
	}
	// archive/zip may skip CRC verification when the recorded CRC is zero.
	if entry.CRC32 == 0 && crc32.ChecksumIEEE(data) != 0 {
		return nil, archiveEntryError(entry.Name, entity.ErrInvalidArchive, "The ZIP entry checksum does not match its contents.")
	}
	return data, nil
}

func flowSizeLimitError(path string, maxFlowSize int) error {
	return &entity.BatchArchiveError{
		Cause: entity.ErrArchiveLimitExceeded, Message: "The uncompressed flow entry exceeds the configured flow size limit.",
		EntryPath: &path, Limit: "flow_size", Max: maxFlowSize,
	}
}

func archiveEntryError(path string, cause error, message string) error {
	return &entity.BatchArchiveError{Cause: cause, Message: message, EntryPath: &path}
}

type archiveEntryReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r archiveEntryReader) Read(data []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(data)
}
