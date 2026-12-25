package entity

import (
	"strings"
	"testing"
)

func TestValidNamespace(t *testing.T) {
	tests := []struct {
		name      string
		namespace string
		want      bool
	}{
		{"empty namespace", "", false},
		{"single letter", "a", true},
		{"single digit", "7", true},
		{"letters digits and interior hyphens", "orders--dev2", true},
		{"63 characters", strings.Repeat("a", 63), true},
		{"64 characters", strings.Repeat("a", 64), false},
		{"leading hyphen", "-orders", false},
		{"trailing hyphen", "orders-", false},
		{"uppercase letter", "Orders", false},
		{"underscore", "orders_dev", false},
		{"slash", "orders/dev", false},
		{"embedded space", "orders dev", false},
		{"non-ASCII letter", "\u00e9", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ValidNamespace(tt.namespace); got != tt.want {
				t.Errorf("ValidNamespace(%q) = %t, want %t", tt.namespace, got, tt.want)
			}
		})
	}
}

func TestValidRepository(t *testing.T) {
	const prefix = "team/"
	tests := []struct {
		name       string
		provider   string
		repository string
		want       bool
	}{
		{"GitHub owner and repository", "github", "Team/flow_service.v2-next", true},
		{"GitLab group and project", "gitlab", "team/flows", true},
		{"GitLab nested groups", "gitlab", "team/platform/data/flows", true},
		{"GitHub nested groups", "github", "team/platform/data/flows", false},
		{"empty path", "github", "", false},
		{"GitHub repository without owner", "github", "flows", false},
		{"GitLab project without group", "gitlab", "flows", false},
		{"leading slash", "gitlab", "/team/flows", false},
		{"trailing slash", "gitlab", "team/flows/", false},
		{"empty interior segment", "gitlab", "team//flows", false},
		{"current directory segment", "gitlab", "team/./flows", false},
		{"parent directory segment", "gitlab", "team/../flows", false},
		{"backslash", "github", "team/fl\\ows", false},
		{"space", "github", "team/nifi flows", false},
		{"full URL", "gitlab", "https://gitlab.example.com/team/flows", false},
		{"1024-byte GitHub path", "github", prefix + strings.Repeat("a", 1024-len(prefix)), true},
		{"1025-byte GitHub path", "github", prefix + strings.Repeat("a", 1025-len(prefix)), false},
		{"1024-byte GitLab path", "gitlab", prefix + strings.Repeat("a", 1024-len(prefix)), true},
		{"1025-byte GitLab path", "gitlab", prefix + strings.Repeat("a", 1025-len(prefix)), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ValidRepository(tt.provider, tt.repository); got != tt.want {
				t.Errorf("ValidRepository(%q, %q) = %t, want %t", tt.provider, tt.repository, got, tt.want)
			}
		})
	}
}

func TestValidSourceBranch(t *testing.T) {
	tests := []struct {
		name   string
		branch string
		want   bool
	}{
		{"empty branch", "", false},
		{"single character", "a", true},
		{"main branch", "main", true},
		{"hierarchical branch", "release/2026.12", true},
		{"at sign within a branch", "release@stable", true},
		{"1024-byte name", strings.Repeat("a", 1024), true},
		{"1025-byte name", strings.Repeat("a", 1025), false},
		{"1024-byte multibyte name", strings.Repeat("\u00e9", 512), true},
		{"1025-byte multibyte name", strings.Repeat("\u00e9", 512) + "a", false},
		{"standalone at sign", "@", false},
		{"reflog expression", "main@{1}", false},
		{"leading hyphen", "-release", false},
		{"full refs heads prefix", "refs/heads/main", false},
		{"trailing dot", "release.", false},
		{"consecutive dots", "release..candidate", false},
		{"leading slash", "/release", false},
		{"trailing slash", "release/", false},
		{"empty interior segment", "release//stable", false},
		{"hidden segment", "release/.stable", false},
		{"lock suffix in a segment", "release.lock/stable", false},
		{"space", "release candidate", false},
		{"control character", "release\tcandidate", false},
		{"DEL character", "release\x7fcandidate", false},
		{"tilde", "release~candidate", false},
		{"caret", "release^candidate", false},
		{"colon", "release:candidate", false},
		{"question mark", "release?candidate", false},
		{"asterisk", "release*candidate", false},
		{"opening bracket", "release[candidate", false},
		{"backslash", "release\\candidate", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ValidSourceBranch(tt.branch); got != tt.want {
				t.Errorf("ValidSourceBranch(%q) = %t, want %t", tt.branch, got, tt.want)
			}
		})
	}
}

func TestValidFlowName(t *testing.T) {
	tests := []struct {
		name string
		flow string
		want bool
	}{
		{"plain name", "orders", true},
		{"dotted name", "orders.v2", true},
		{"uppercase extension-like text", "orders.JSON.to.csv", true},
		{"JSON prefix", ".json-orders", false},
		{"embedded JSON substring", "orders.json.to.csv", false},
		{"JSON suffix", "orders.json", false},
		{"repeated JSON substring", "orders.json.to.json.csv", false},
		{"empty name", "", false},
		{"multiple path segments", "orders/v2", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ValidFlowName(tt.flow); got != tt.want {
				t.Errorf("ValidFlowName(%q) = %t, want %t", tt.flow, got, tt.want)
			}
		})
	}
}
