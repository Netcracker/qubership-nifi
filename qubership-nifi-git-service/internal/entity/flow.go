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

const MaxFlowSize = 10 << 20

type FlowImportRequest struct {
	Namespace  string
	BucketName string
	FlowName   string
	Flow       map[string]any
}

type FlowImportResponse struct {
	Provider      string `json:"provider"`
	Repository    string `json:"repository"`
	BranchName    string `json:"branchName"`
	CommitSHA     string `json:"commitSha"`
	CommitCreated bool   `json:"commitCreated"`
	Path          string `json:"path"`
}

type GitFile struct {
	Content       []byte
	BlobSHA       string
	LastCommitSHA string
}

type GitCommit struct {
	SHA       string
	ParentSHA string
}

type ChildReferenceError struct {
	Cause     error
	Reference map[string]any
}

func (err *ChildReferenceError) Error() string { return err.Cause.Error() }
func (err *ChildReferenceError) Unwrap() error { return err.Cause }

type GitHTTPError struct {
	Status int
}

func (err *GitHTTPError) Error() string { return "Git API did not confirm the requested operation" }
func (err *GitHTTPError) Unwrap() error { return ErrGitProvider }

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

func ValidGitSHA(sha string) bool { return gitSHAPattern.MatchString(sha) }

func ValidFlowSegment(segment string) bool {
	return segment != "" && segment != "." && segment != ".." &&
		!strings.EqualFold(segment, ".git") && utf8.ValidString(segment) &&
		strings.IndexFunc(segment, func(r rune) bool {
			return r < ' ' || r == 127 || r == '/' || r == '\\'
		}) == -1
}

func ValidFlowName(name string) bool {
	return ValidFlowSegment(name) && !strings.HasSuffix(name, ".json")
}

func FlowPath(bucket, flow string) string {
	return "nifi/versioned-flow/" + bucket + "/" + flow + ".json"
}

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
