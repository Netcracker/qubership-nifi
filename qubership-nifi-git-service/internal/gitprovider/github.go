package gitprovider

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

// GitHub implements Git operations through the GitHub REST API.
type GitHub struct{ gitAPI }

// NewGitHub creates a GitHub client for the given API base URL and token.
func NewGitHub(baseURL, token string) GitHub {
	return GitHub{newAPI("github", baseURL, token)}
}

// WithoutResponseSizeLimit returns a copy with no size limit on successful JSON responses.
func (api GitHub) WithoutResponseSizeLimit() GitHub {
	api.unlimitedJSONBody = true
	return api
}

func githubRepository(repository string) string {
	owner, name, _ := strings.Cut(repository, "/")
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name)
}

func (api GitHub) CheckRepository(ctx context.Context, repository string) error {
	return api.request(ctx, checkRepository, http.MethodGet, githubRepository(repository), nil, nil)
}

func (api GitHub) BranchSHA(ctx context.Context, repository, branch string) (string, error) {
	var result struct {
		Commit struct{ SHA string }
	}
	err := api.request(ctx, readBranch, http.MethodGet, githubRepository(repository)+"/branches/"+url.PathEscape(branch), nil, &result)
	return api.checkedSHA(ctx, readBranch, result.Commit.SHA, err)
}

func (api GitHub) CreateBranch(ctx context.Context, repository, branch, sha string) (string, error) {
	var result struct {
		Object struct{ SHA string }
	}
	body := map[string]string{"ref": "refs/heads/" + branch, "sha": sha}
	err := api.request(ctx, createBranch, http.MethodPost, githubRepository(repository)+"/git/refs", body, &result)
	return api.checkedSHA(ctx, createBranch, result.Object.SHA, err)
}
