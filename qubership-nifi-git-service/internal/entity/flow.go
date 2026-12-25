package entity

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"
)

// MaxFlowSize is the maximum flow request size in bytes.
const MaxFlowSize = 10 << 20

// FlowImportRequest identifies the destination namespace, bucket, and flow snapshot to import.
type FlowImportRequest struct {
	Namespace  string
	BucketName string
	FlowName   string
	Flow       map[string]any
}

// FlowImportResponse identifies the stored flow version and whether this request created its commit.
type FlowImportResponse struct {
	Provider      string `json:"provider"`
	Repository    string `json:"repository"`
	BranchName    string `json:"branchName"`
	CommitSHA     string `json:"commitSha"`
	CommitCreated bool   `json:"commitCreated"`
	Path          string `json:"path"`
}

// GitFile holds file data and the Git identifiers used to locate or update it.
type GitFile struct {
	Content       []byte
	BlobSHA       string
	LastCommitSHA string
}

// GitCommit identifies a commit. ParentSHA is set when the provider confirms a single parent.
type GitCommit struct {
	SHA       string
	ParentSHA string
}

// ChildReferenceError associates a child flow lookup failure with the original flow coordinates.
type ChildReferenceError struct {
	Cause     error
	Reference map[string]any
}

func (err *ChildReferenceError) Error() string { return err.Cause.Error() }
func (err *ChildReferenceError) Unwrap() error { return err.Cause }

// GitHTTPError preserves the HTTP status of an unconfirmed upstream Git operation.
type GitHTTPError struct {
	Status int
}

func (err *GitHTTPError) Error() string { return "Git API did not confirm the requested operation" }
func (err *GitHTTPError) Unwrap() error { return ErrGitProvider }

// GitRequestNotSentError identifies a request that failed before it was handed to the HTTP client.
type GitRequestNotSentError struct {
	Cause error
}

func (err *GitRequestNotSentError) Error() string { return err.Cause.Error() }
func (err *GitRequestNotSentError) Unwrap() error { return err.Cause }

// UnconfirmedFlowWriteError identifies a write whose effect on the target branch could not be verified.
type UnconfirmedFlowWriteError struct {
	Cause error
}

func (err *UnconfirmedFlowWriteError) Error() string { return err.Cause.Error() }
func (err *UnconfirmedFlowWriteError) Unwrap() error { return err.Cause }

var (
	ErrInvalidFlowRequest       = errors.New("invalid flow import request")
	ErrInvalidFlowFile          = errors.New("flow must contain a valid JSON object")
	ErrInvalidCoordinates       = errors.New("versionedFlowCoordinates contains invalid fields")
	ErrGitReferenceNotFound     = errors.New("git commit not found")
	ErrTargetBranchNotFound     = errors.New("target branch not found")
	ErrTargetBranchChanged      = errors.New("verified git snapshot is no longer reachable from the target branch")
	ErrTargetPathConflict       = errors.New("target path conflicts with an existing Git entry")
	ErrChildFlowNotFound        = errors.New("child flow not found")
	ErrChildFlowVersionNotFound = errors.New("child flow version not found")
	gitSHAPattern               = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

// ValidGitSHA reports whether sha is a full lowercase SHA-1 or SHA-256 object ID.
func ValidGitSHA(sha string) bool { return gitSHAPattern.MatchString(sha) }

// ValidFlowSegment reports whether segment is a safe single component of a Git flow path.
func ValidFlowSegment(segment string) bool {
	return segment != "" && segment != "." && segment != ".." &&
		!strings.EqualFold(segment, ".git") && utf8.ValidString(segment) &&
		strings.IndexFunc(segment, func(r rune) bool {
			return r < ' ' || r == 127 || r == '/' || r == '\\'
		}) == -1
}

// ValidFlowName reports whether name is a valid flow path segment without any .json substring.
func ValidFlowName(name string) bool {
	return ValidFlowSegment(name) && !strings.Contains(name, ".json")
}

// FlowPath returns the repository-relative NiFi snapshot path for a bucket and flow.
func FlowPath(bucket, flow string) string {
	return "nifi/versioned-flows/" + bucket + "/" + flow + ".json"
}

// DecodeFlow decodes a single UTF-8 JSON object and preserves numbers as [json.Number].
func DecodeFlow(data []byte) (map[string]any, error) {
	if !utf8.Valid(data) {
		return nil, ErrInvalidFlowFile
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var flow map[string]any
	if decoder.Decode(&flow) != nil || flow == nil || decoder.Decode(new(any)) != io.EOF {
		return nil, ErrInvalidFlowFile
	}
	return flow, nil
}
