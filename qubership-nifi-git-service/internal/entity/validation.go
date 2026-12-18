package entity

import (
	"regexp"
	"strings"
)

var (
	namespacePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	repositoryPart   = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
)

func ValidNamespace(namespace string) bool {
	return namespacePattern.MatchString(namespace)
}

func ValidRepository(provider, repository string) bool {
	if len(repository) > 1024 {
		return false
	}
	parts := strings.Split(repository, "/")
	if len(parts) < 2 || (provider == "github" && len(parts) != 2) {
		return false
	}
	for _, part := range parts {
		if part == "." || part == ".." || !repositoryPart.MatchString(part) {
			return false
		}
	}
	return true
}

func ValidSourceBranch(branch string) bool {
	if branch == "" || branch == "@" || len(branch) > 1024 || strings.HasPrefix(branch, "-") ||
		strings.HasPrefix(branch, "refs/heads/") || strings.HasSuffix(branch, ".") ||
		strings.Contains(branch, "..") || strings.Contains(branch, "@{") {
		return false
	}
	for _, part := range strings.Split(branch, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return strings.IndexFunc(branch, func(r rune) bool {
		return r <= ' ' || r == 127 || strings.ContainsRune("~^:?*[\\", r)
	}) == -1
}
