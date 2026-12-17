package entity

import "errors"

type BranchRequest struct {
	Namespace    string  `json:"namespace"`
	Repository   *string `json:"repository"`
	SourceBranch *string `json:"sourceBranch"`
}

type BranchResponse struct {
	Provider      string `json:"provider"`
	Repository    string `json:"repository"`
	BranchName    string `json:"branchName"`
	CommitSHA     string `json:"commitSha"`
	BranchCreated bool   `json:"branchCreated"`
}

var (
	ErrInvalidBranchRequest = errors.New("invalid branch request")
	ErrRepositoryNotFound   = errors.New("repository not found")
	ErrSourceBranchNotFound = errors.New("source branch not found")
	ErrBranchForbidden      = errors.New("branch creation forbidden")
	ErrGitNotFound          = errors.New("Git provider resource not found")
	ErrGitProvider          = errors.New("Git provider did not confirm the result")
)
