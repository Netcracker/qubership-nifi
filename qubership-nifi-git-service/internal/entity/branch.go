package entity

import "errors"

type BranchRequest struct {
	Namespace    string  `json:"namespace"`
	SourceBranch *string `json:"sourceBranch"`
}

type BranchResponse struct {
	Provider      string `json:"provider"`
	Repository    string `json:"repository"`
	BranchName    string `json:"branchName"`
	CommitSHA     string `json:"commitSha"`
	BranchCreated bool   `json:"branchCreated"`
}

type GitAuthenticationError struct {
	Operation string
}

func (err *GitAuthenticationError) Error() string {
	return "git provider authentication failed while " + err.Operation
}

type GitPermissionError struct {
	Operation string
	Write     bool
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
