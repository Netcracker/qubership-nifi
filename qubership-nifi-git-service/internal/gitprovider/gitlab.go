package gitprovider

import (
	"context"
	"net/http"
	"net/url"
)

// GitLab implements Git operations through the GitLab REST API.
type GitLab struct{ gitAPI }

// NewGitLab creates a GitLab client for the given API base URL and token.
func NewGitLab(baseURL, token string) GitLab {
	return GitLab{newAPI("gitlab", baseURL, token)}
}

// WithoutResponseSizeLimit returns a copy with no size limit on successful JSON responses.
func (api GitLab) WithoutResponseSizeLimit() GitLab {
	api.unlimitedJSONBody = true
	return api
}

func gitlabProject(repository string) string {
	return "/projects/" + url.PathEscape(repository)
}

type gitlabBranch struct {
	Commit struct{ ID string }
}

func (api GitLab) CheckRepository(ctx context.Context, repository string) error {
	return api.request(ctx, checkRepository, http.MethodGet, gitlabProject(repository), nil, nil)
}

func (api GitLab) BranchSHA(ctx context.Context, repository, branch string) (string, error) {
	var result gitlabBranch
	path := gitlabProject(repository) + "/repository/branches/" + url.PathEscape(branch)
	err := api.request(ctx, readBranch, http.MethodGet, path, nil, &result)
	return api.checkedSHA(ctx, readBranch, result.Commit.ID, err)
}

func (api GitLab) CreateBranch(ctx context.Context, repository, branch, sha string) (string, error) {
	var result gitlabBranch
	body := map[string]string{"branch": branch, "ref": sha}
	err := api.request(ctx, createBranch, http.MethodPost, gitlabProject(repository)+"/repository/branches", body, &result)
	return api.checkedSHA(ctx, createBranch, result.Commit.ID, err)
}
