package entity

import (
	"errors"
	"math"
	"strings"
)

// BatchMultipartOverhead is the number of bytes reserved for multipart data beyond the ZIP archive.
const BatchMultipartOverhead = 64 << 10

// MaxBatchArchiveSize is the largest ZIP size that leaves room for multipart overhead in an int.
const MaxBatchArchiveSize = math.MaxInt - BatchMultipartOverhead

// DefaultBatchFlowSize is the default maximum uncompressed size of one archived flow, in bytes.
const DefaultBatchFlowSize = 64 << 20

// MaxBatchFlowSize is the largest permitted flow size, leaving room to read one additional byte.
const MaxBatchFlowSize = math.MaxInt - 1

// BatchImportRequest holds a ZIP archive and the namespace that determines its target branch.
type BatchImportRequest struct {
	Namespace string
	Archive   []byte
}

// BatchStatus is the overall outcome of a batch import.
type BatchStatus string

const (
	BatchStatusSucceeded          BatchStatus = "succeeded"
	BatchStatusPartiallySucceeded BatchStatus = "partially_succeeded"
	BatchStatusFailed             BatchStatus = "failed"
	BatchStatusUnknown            BatchStatus = "unknown"
)

// BatchFlowStatus is the outcome of importing an individual flow from an archive.
type BatchFlowStatus string

const (
	BatchFlowStatusCommitted BatchFlowStatus = "committed"
	BatchFlowStatusUnchanged BatchFlowStatus = "unchanged"
	BatchFlowStatusFailed    BatchFlowStatus = "failed"
	BatchFlowStatusSkipped   BatchFlowStatus = "skipped"
	BatchFlowStatusUnknown   BatchFlowStatus = "unknown"
)

// BatchImportResponse contains the target and outcome of each flow in a processed batch.
type BatchImportResponse struct {
	Provider   string            `json:"provider"`
	Repository string            `json:"repository"`
	BranchName string            `json:"branchName"`
	Status     BatchStatus       `json:"status"`
	Results    []BatchFlowResult `json:"results"`
	Code       string            `json:"code,omitempty"`
	Message    string            `json:"message,omitempty"`
}

// BatchFlowResult identifies a repository-relative flow path and its import outcome.
// Successful results contain a confirmed commit SHA. Other results contain an error.
type BatchFlowResult struct {
	Path      string          `json:"path"`
	Status    BatchFlowStatus `json:"status"`
	CommitSHA string          `json:"commitSha,omitempty"`
	Error     *BatchFlowError `json:"error,omitempty"`
}

// BatchFlowError describes why an individual flow could not be imported or confirmed.
type BatchFlowError struct {
	Code           string         `json:"code"`
	Message        string         `json:"message"`
	ChildReference map[string]any `json:"childReference,omitempty"`
}

var (
	ErrInvalidArchive          = errors.New("invalid ZIP archive")
	ErrArchiveLimitExceeded    = errors.New("batch archive size limit exceeded")
	ErrInvalidFlowDependencies = errors.New("invalid flow dependencies")
	ErrDependencyNotImported   = errors.New("dependency not imported")
)

// BatchArchiveError describes a preflight failure, including the entry path and size limit when applicable.
type BatchArchiveError struct {
	Cause     error
	Message   string
	EntryPath *string
	Limit     string
	Max       int
}

func (err *BatchArchiveError) Error() string { return err.Message }
func (err *BatchArchiveError) Unwrap() error { return err.Cause }

// ValidArchivePath reports whether a path consists of safe, relative ZIP path components without a trailing slash.
func ValidArchivePath(path string) bool {
	if len(path) >= 2 && path[1] == ':' &&
		((path[0] >= 'A' && path[0] <= 'Z') || (path[0] >= 'a' && path[0] <= 'z')) {
		return false
	}
	for _, segment := range strings.Split(path, "/") {
		if !ValidFlowSegment(segment) {
			return false
		}
	}
	return true
}
