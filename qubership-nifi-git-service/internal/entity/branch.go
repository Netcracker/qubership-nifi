// Package entity defines requests, results, errors, and validation rules shared by the Git service.
package entity

import "errors"

// BranchRequest identifies a namespace and an optional source branch for a new Git branch.
type BranchRequest struct {
	Namespace    string  `json:"namespace"`
	SourceBranch *string `json:"sourceBranch"`
}

// BranchResponse identifies the confirmed branch and indicates whether this request created it.
type BranchResponse struct {
	Provider      string `json:"provider"`
	Repository    string `json:"repository"`
	BranchName    string `json:"branchName"`
	CommitSHA     string `json:"commitSha"`
	BranchCreated bool   `json:"branchCreated"`
}

// GitAuthenticationError identifies an operation rejected because Git authentication failed.
type GitAuthenticationError struct {
	Operation string
}

func (err *GitAuthenticationError) Error() string {
	return "git provider authentication failed while " + err.Operation
}

// GitPermissionError identifies a denied Git operation and whether it was a write.
// Global is set when the provider identifies a repository-wide or branch-wide restriction.
type GitPermissionError struct {
	Operation string
	Write     bool
	Global    bool
}

func (err *GitPermissionError) Error() string {
	return "git provider denied access while " + err.Operation
}

var (
	ErrInvalidBranchRequest = errors.New("invalid branch request")
	ErrRepositoryNotFound   = errors.New("repository not found")
	ErrSourceBranchNotFound = errors.New("source branch not found")
	ErrGitNotFound          = errors.New("git provider resource not found")
	ErrGitProvider          = errors.New("git provider did not confirm the result")
	ErrGitRateLimited       = errors.New("git provider rate limit exceeded")
)
