package gitprovider

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
)

const (
	readFile              = "reading a flow file"
	readTree              = "reading a Git tree"
	readCommit            = "reading a commit"
	writeFile             = "writing a flow file"
	githubObjectMediaType = "application/vnd.github.object+json"
)

var (
	errMissingGitDirectory = errors.New("git directory not found")
	errEmptyGitDirectory   = errors.New("git directory listing is empty")
)

type treeEntry struct {
	Path string
	Type string
	Mode string
	SHA  string
	ID   string
}

type githubContent struct {
	Type            string
	Path            string
	SHA             string
	Encoding        string
	Content         string
	Target          string
	SubmoduleGitURL string `json:"submodule_git_url"`
	Entries         []githubContent
}

func regularFile(entry treeEntry) bool {
	return entry.Type == "blob" && (entry.Mode == "100644" || entry.Mode == "100755")
}

func findTreeEntry(entries []treeEntry, path string) (treeEntry, error) {
	for _, entry := range entries {
		if entry.Path == path {
			return entry, nil
		}
	}
	return treeEntry{}, entity.ErrGitNotFound
}

func decodeContent(encoding, content string) ([]byte, error) {
	if encoding != "base64" {
		return nil, entity.ErrGitProvider
	}
	decoded, err := base64.StdEncoding.DecodeString(content)
	if err != nil {
		return nil, entity.ErrGitProvider
	}
	return decoded, nil
}

func escapedFilePath(path string) string {
	parts := strings.Split(path, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "/")
}

func parentDirectory(path string) string {
	i := strings.LastIndexByte(path, '/')
	if i < 0 {
		return ""
	}
	return path[:i]
}

func (api GitHub) getContent(ctx context.Context, base, ref, path string, responseLimit int) (githubContent, error) {
	query := url.Values{"ref": {ref}}
	var content githubContent
	_, err := api.requestWithAccept(ctx, readFile, http.MethodGet,
		base+"/contents/"+escapedFilePath(path)+"?"+query.Encode(), nil, &content, githubObjectMediaType, responseLimit)
	return content, err
}

func (api GitHub) fileContent(ctx context.Context, repository, ref, path string) (githubContent, error) {
	base := githubRepository(repository)
	file, err := api.getContent(ctx, base, ref, path, 0)
	if err != nil && !errors.Is(err, entity.ErrGitNotFound) {
		return githubContent{}, err
	}
	if err == nil {
		if file.Type != "file" || file.Target != "" || file.SubmoduleGitURL != "" || file.Entries != nil {
			if file.Type == "" && file.Entries == nil {
				return githubContent{}, entity.ErrGitProvider
			}
			return githubContent{}, entity.ErrTargetPathConflict
		}
		if file.Path == "" || !entity.ValidGitSHA(file.SHA) {
			return githubContent{}, entity.ErrGitProvider
		}
		if file.Path != path {
			return githubContent{}, entity.ErrTargetPathConflict
		}
	}
	// The contents endpoint can dereference a symlink to a regular file. Check
	// the entry in its containing directory before using the blob SHA.
	entrySHA, lookupErr := api.githubEntrySHA(ctx, base, ref, path)
	if lookupErr != nil {
		if err == nil && errors.Is(lookupErr, entity.ErrGitNotFound) {
			return githubContent{}, entity.ErrGitProvider
		}
		return githubContent{}, lookupErr
	}
	if err != nil || entrySHA != file.SHA {
		return githubContent{}, entity.ErrGitProvider
	}
	return file, nil
}

func (api GitHub) githubEntrySHA(ctx context.Context, base, ref, path string) (string, error) {
	directory, err := api.getContent(ctx, base, ref, parentDirectory(path), maxGitResponseSize)
	if err == nil {
		if directory.Entries == nil {
			if directory.Type != "" && directory.Type != "dir" {
				return "", entity.ErrTargetPathConflict
			}
			return "", entity.ErrGitProvider
		}
		for _, entry := range directory.Entries {
			if entry.Path == path {
				if entry.Type != "file" || entry.Target != "" || entry.SubmoduleGitURL != "" {
					return "", entity.ErrTargetPathConflict
				}
				return api.checkedSHA(ctx, readTree, entry.SHA, nil)
			}
		}
		if len(directory.Entries) < 1000 {
			return "", entity.ErrGitNotFound
		}
	} else if !errors.Is(err, entity.ErrGitNotFound) {
		return "", err
	}
	// A missing containing directory or a full contents listing leaves the
	// path type uncertain. Inspect the tree in those cases.
	return api.githubTreeEntrySHA(ctx, base, ref, path)
}

func (api GitHub) githubTreeEntrySHA(ctx context.Context, base, ref, path string) (string, error) {
	var commit struct {
		SHA  string
		Tree struct{ SHA string }
	}
	if err := api.request(ctx, readCommit, http.MethodGet, base+"/git/commits/"+url.PathEscape(ref), nil, &commit); err != nil {
		if errors.Is(err, entity.ErrGitNotFound) {
			err = entity.ErrGitReferenceNotFound
		}
		return "", err
	}
	if commit.SHA != ref {
		return "", entity.ErrGitProvider
	}
	treeSHA, err := api.checkedSHA(ctx, readCommit, commit.Tree.SHA, nil)
	if err != nil {
		return "", err
	}
	parts := strings.Split(path, "/")
	for i, part := range parts {
		var tree struct {
			Tree      []treeEntry
			Truncated bool
		}
		if err := api.request(ctx, readTree, http.MethodGet, base+"/git/trees/"+treeSHA, nil, &tree); err != nil {
			return "", missingGitObject(err)
		}
		if tree.Tree == nil {
			return "", entity.ErrGitProvider
		}
		entry, err := findTreeEntry(tree.Tree, part)
		if err != nil {
			if tree.Truncated {
				return "", entity.ErrGitProvider
			}
			return "", err
		}
		if i == len(parts)-1 {
			if !regularFile(entry) {
				return "", entity.ErrTargetPathConflict
			}
			return api.checkedSHA(ctx, readTree, entry.SHA, nil)
		}
		if entry.Type != "tree" {
			return "", entity.ErrTargetPathConflict
		}
		treeSHA, err = api.checkedSHA(ctx, readTree, entry.SHA, nil)
		if err != nil {
			return "", err
		}
	}
	return "", entity.ErrGitProvider
}

// FileMetadata returns the verified blob identifier of a regular file at ref.
func (api GitHub) FileMetadata(ctx context.Context, repository, ref, path string) (entity.GitFile, error) {
	file, err := api.fileContent(ctx, repository, ref, path)
	return entity.GitFile{BlobSHA: file.SHA}, err
}

func (api GitHub) ReadFile(ctx context.Context, repository, ref, path string) (entity.GitFile, error) {
	file, err := api.fileContent(ctx, repository, ref, path)
	if err != nil {
		return entity.GitFile{}, err
	}
	if file.Encoding == "none" && file.Content == "" {
		return api.readBlob(ctx, githubRepository(repository), file.SHA)
	}
	data, err := decodeContent(file.Encoding, file.Content)
	return entity.GitFile{Content: data, BlobSHA: file.SHA}, err
}

func (api GitHub) readBlob(ctx context.Context, base, sha string) (entity.GitFile, error) {
	if !entity.ValidGitSHA(sha) {
		return entity.GitFile{}, entity.ErrGitProvider
	}
	var blob struct {
		SHA      string
		Encoding string
		Content  string
	}
	if _, err := api.requestWithAccept(ctx, readFile, http.MethodGet, base+"/git/blobs/"+sha, nil, &blob, "application/json", 0); err != nil {
		return entity.GitFile{}, missingGitObject(err)
	}
	if blob.SHA != sha {
		return entity.GitFile{}, entity.ErrGitProvider
	}
	data, err := decodeContent(blob.Encoding, blob.Content)
	return entity.GitFile{Content: data, BlobSHA: sha}, err
}

// FileVersion returns the most recent commit that changed path at ref.
func (api GitHub) FileVersion(ctx context.Context, repository, ref, path string, _ entity.GitFile) (string, error) {
	query := url.Values{"sha": {ref}, "path": {path}, "per_page": {"1"}}
	var commits []struct{ SHA string }
	err := api.request(ctx, readCommit, http.MethodGet, githubRepository(repository)+"/commits?"+query.Encode(), nil, &commits)
	if err != nil {
		return "", err
	}
	if len(commits) == 0 {
		return "", entity.ErrGitNotFound
	}
	return api.checkedSHA(ctx, readCommit, commits[0].SHA, nil)
}

// WriteFile creates a file when previous is nil or uses its blob SHA for an update.
func (api GitHub) WriteFile(ctx context.Context, repository, branch, path, message string, data []byte, previous *entity.GitFile) (entity.GitCommit, error) {
	body := map[string]string{
		"message": message,
		"branch":  branch,
		"content": base64.StdEncoding.EncodeToString(data),
	}
	if previous != nil {
		body["sha"] = previous.BlobSHA
	}
	var result struct {
		Commit struct {
			SHA     string
			Parents []struct{ SHA string }
		}
	}
	err := api.request(ctx, writeFile, http.MethodPut, githubRepository(repository)+"/contents/"+escapedFilePath(path), body, &result)
	sha, err := api.checkedSHA(ctx, writeFile, result.Commit.SHA, err)
	commit := entity.GitCommit{SHA: sha}
	if len(result.Commit.Parents) == 1 && entity.ValidGitSHA(result.Commit.Parents[0].SHA) {
		commit.ParentSHA = result.Commit.Parents[0].SHA
	}
	return commit, err
}

func gitlabFilePath(base, ref, path string) string {
	query := url.Values{"ref": {ref}}
	return base + "/files/" + url.PathEscape(path) + "?" + query.Encode()
}

// FileMetadata returns the verified blob and last commit identifiers of a regular file at ref.
func (api GitLab) FileMetadata(ctx context.Context, repository, ref, path string) (entity.GitFile, error) {
	base := gitlabProject(repository) + "/repository"
	headers, err := api.requestWithHeaders(ctx, readFile, http.MethodHead, gitlabFilePath(base, ref, path), nil, nil)
	file := entity.GitFile{
		BlobSHA:       headers.Get("X-Gitlab-Blob-Id"),
		LastCommitSHA: headers.Get("X-Gitlab-Last-Commit-Id"),
	}
	if err == nil && (headers.Get("X-Gitlab-File-Path") != path || headers.Get("X-Gitlab-Commit-Id") != ref ||
		!entity.ValidGitSHA(file.BlobSHA) || !entity.ValidGitSHA(file.LastCommitSHA)) {
		return entity.GitFile{}, entity.ErrGitProvider
	}
	if err := api.verifyGitLabFile(ctx, base, ref, path, file.BlobSHA, err); err != nil {
		return entity.GitFile{}, err
	}
	return file, nil
}

func (api GitLab) ReadFile(ctx context.Context, repository, ref, path string) (entity.GitFile, error) {
	base := gitlabProject(repository) + "/repository"
	var file struct {
		FilePath     string `json:"file_path"`
		BlobID       string `json:"blob_id"`
		LastCommitID string `json:"last_commit_id"`
		CommitID     string `json:"commit_id"`
		Encoding     string
		Content      string
	}
	_, err := api.requestWithAccept(ctx, readFile, http.MethodGet, gitlabFilePath(base, ref, path), nil, &file, "application/json", 0)
	if err == nil && (file.FilePath != path || file.CommitID != ref || !entity.ValidGitSHA(file.BlobID) || !entity.ValidGitSHA(file.LastCommitID)) {
		return entity.GitFile{}, entity.ErrGitProvider
	}
	if err := api.verifyGitLabFile(ctx, base, ref, path, file.BlobID, err); err != nil {
		return entity.GitFile{}, err
	}
	data, err := decodeContent(file.Encoding, file.Content)
	return entity.GitFile{Content: data, BlobSHA: file.BlobID, LastCommitSHA: file.LastCommitID}, err
}

func (api GitLab) verifyGitLabFile(ctx context.Context, base, ref, path, blobSHA string, readErr error) error {
	if readErr != nil && !errors.Is(readErr, entity.ErrGitNotFound) {
		return readErr
	}
	entry, err := api.gitlabTreeEntry(ctx, base, ref, parentDirectory(path), path)
	if errors.Is(err, errMissingGitDirectory) || errors.Is(err, errEmptyGitDirectory) {
		entry, err = api.gitlabTreePath(ctx, base, ref, path)
	}
	if err != nil {
		if readErr == nil && errors.Is(err, entity.ErrGitNotFound) {
			return entity.ErrGitProvider
		}
		return err
	}
	if !regularFile(entry) {
		return entity.ErrTargetPathConflict
	}
	if readErr != nil || entry.ID != blobSHA {
		return entity.ErrGitProvider
	}
	return nil
}

func (api GitLab) gitlabTreePath(ctx context.Context, base, ref, path string) (treeEntry, error) {
	parts := strings.Split(path, "/")
	for i := range parts {
		entry, err := api.gitlabTreeEntry(ctx, base, ref, strings.Join(parts[:i], "/"), strings.Join(parts[:i+1], "/"))
		if err != nil {
			if errors.Is(err, errMissingGitDirectory) {
				return treeEntry{}, entity.ErrGitProvider
			}
			if errors.Is(err, errEmptyGitDirectory) {
				return treeEntry{}, entity.ErrGitNotFound
			}
			return treeEntry{}, err
		}
		if i == len(parts)-1 {
			return entry, nil
		}
		if entry.Type != "tree" {
			return treeEntry{}, entity.ErrTargetPathConflict
		}
	}
	return treeEntry{}, entity.ErrGitProvider
}

func (api GitLab) gitlabTreeEntry(ctx context.Context, base, ref, parent, path string) (treeEntry, error) {
	query := url.Values{"ref": {ref}, "per_page": {"100"}}
	if parent != "" {
		query.Set("path", parent)
	}
	for page := 1; ; page++ {
		query.Set("page", strconv.Itoa(page))
		var entries []treeEntry
		headers, err := api.requestWithHeaders(ctx, readTree, http.MethodGet, base+"/tree?"+query.Encode(), nil, &entries)
		if err != nil {
			if errors.Is(err, entity.ErrGitNotFound) {
				if parent == "" {
					return treeEntry{}, entity.ErrGitReferenceNotFound
				}
				return treeEntry{}, errMissingGitDirectory
			}
			return treeEntry{}, err
		}
		if entries == nil {
			return treeEntry{}, entity.ErrGitProvider
		}
		// GitLab versions prior to 17.7 return an empty list for a missing
		// directory. Verify its ancestors before classifying a missing file.
		if page == 1 && parent != "" && len(entries) == 0 {
			return treeEntry{}, errEmptyGitDirectory
		}
		entry, err := findTreeEntry(entries, path)
		if err == nil || len(entries) < 100 || lastGitLabPage(headers) {
			return entry, err
		}
	}
}

// FileVersion returns the validated last commit SHA from the supplied file metadata.
func (api GitLab) FileVersion(_ context.Context, _, _, _ string, file entity.GitFile) (string, error) {
	if !entity.ValidGitSHA(file.LastCommitSHA) {
		return "", entity.ErrGitProvider
	}
	return file.LastCommitSHA, nil
}

// WriteFile creates a file when previous is nil or uses its last commit SHA for an update.
func (api GitLab) WriteFile(ctx context.Context, repository, branch, path, message string, data []byte, previous *entity.GitFile) (entity.GitCommit, error) {
	action := map[string]string{
		"action":    "create",
		"file_path": path,
		"content":   base64.StdEncoding.EncodeToString(data),
		"encoding":  "base64",
	}
	if previous != nil {
		action["action"] = "update"
		action["last_commit_id"] = previous.LastCommitSHA
	}
	body := struct {
		Branch        string              `json:"branch"`
		CommitMessage string              `json:"commit_message"`
		Actions       []map[string]string `json:"actions"`
	}{branch, message, []map[string]string{action}}
	var result struct {
		ID        string
		ParentIDs []string `json:"parent_ids"`
	}
	err := api.request(ctx, writeFile, http.MethodPost, gitlabProject(repository)+"/repository/commits", body, &result)
	sha, err := api.checkedSHA(ctx, writeFile, result.ID, err)
	commit := entity.GitCommit{SHA: sha}
	if len(result.ParentIDs) == 1 && entity.ValidGitSHA(result.ParentIDs[0]) {
		commit.ParentSHA = result.ParentIDs[0]
	}
	return commit, err
}

func missingGitObject(err error) error {
	if errors.Is(err, entity.ErrGitNotFound) {
		return entity.ErrGitProvider
	}
	return err
}

func lastGitLabPage(headers http.Header) bool {
	_, supplied := headers["X-Next-Page"]
	return supplied && headers.Get("X-Next-Page") == ""
}

func (api GitHub) IsAncestor(ctx context.Context, repository, ancestor, descendant string) (bool, error) {
	query := url.Values{"per_page": {"1"}}
	var result struct {
		MergeBaseCommit struct{ SHA string } `json:"merge_base_commit"`
	}
	err := api.request(ctx, readCommit, http.MethodGet, githubRepository(repository)+"/compare/"+ancestor+"..."+descendant+"?"+query.Encode(), nil, &result)
	if errors.Is(err, entity.ErrGitNotFound) {
		return false, nil
	}
	base, err := api.checkedSHA(ctx, readCommit, result.MergeBaseCommit.SHA, err)
	return base == ancestor, err
}

func (api GitLab) IsAncestor(ctx context.Context, repository, ancestor, descendant string) (bool, error) {
	query := url.Values{"refs[]": {ancestor, descendant}}
	var result struct{ ID string }
	err := api.request(ctx, readCommit, http.MethodGet, gitlabProject(repository)+"/repository/merge_base?"+query.Encode(), nil, &result)
	if errors.Is(err, entity.ErrGitNotFound) {
		return false, nil
	}
	base, err := api.checkedSHA(ctx, readCommit, result.ID, err)
	return base == ancestor, err
}
