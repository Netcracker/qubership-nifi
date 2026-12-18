package config

import (
	"strings"
	"testing"
)

func TestLoadRepository(t *testing.T) {
	const repository = "platform/data/nifi-flows"
	t.Setenv("GIT_PROVIDER", "gitlab")
	t.Setenv("GIT_API_URL", "https://gitlab.example.com/api/v4")
	t.Setenv("GIT_DEFAULT_REPOSITORY", repository)
	t.Setenv("GIT_TOKEN", "test-git-token")
	t.Setenv("SERVICE_TOKEN", "test-service-token")
	t.Setenv("LISTEN_ADDR", "")

	t.Run("reads GIT_DEFAULT_REPOSITORY", func(t *testing.T) {
		cfg, err := Load()
		if err != nil {
			t.Fatalf("Load() with GIT_DEFAULT_REPOSITORY=%q returned error: %v", repository, err)
		}
		if cfg.Repository != repository {
			t.Errorf("Load().Repository = %q, want %q", cfg.Repository, repository)
		}
	})

	t.Run("rejects an empty GIT_DEFAULT_REPOSITORY", func(t *testing.T) {
		t.Setenv("GIT_DEFAULT_REPOSITORY", "")
		cfg, err := Load()
		if err == nil || !strings.Contains(err.Error(), "GIT_DEFAULT_REPOSITORY") {
			t.Errorf("Load() with an empty GIT_DEFAULT_REPOSITORY returned repository %q and error %v, want a repository configuration error", cfg.Repository, err)
		}
	})
}
