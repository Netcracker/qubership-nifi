package config

import (
	"os"
	"testing"
)

func TestLoad(t *testing.T) {
	tests := []struct {
		name       string
		apiURL     string
		listenAddr string
		want       Settings
	}{
		{
			name:       "github with custom listen address",
			apiURL:     "https://github.example.com/api/v3///",
			listenAddr: ":9090",
			want: Settings{
				Provider:     "github",
				APIURL:       "https://github.example.com/api/v3",
				Repository:   "owner/repo",
				GitToken:     "github-git-token",
				ServiceToken: "github-service-token",
				ListenAddr:   ":9090",
			},
		},
		{
			name:   "gitlab with default listen address",
			apiURL: "https://gitlab.example.com/api/v4",
			want: Settings{
				Provider:     "gitlab",
				APIURL:       "https://gitlab.example.com/api/v4",
				Repository:   "platform/data/nifi-flows",
				GitToken:     "gitlab-git-token",
				ServiceToken: "gitlab-service-token",
				ListenAddr:   ":8080",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("GIT_PROVIDER", tt.want.Provider)
			t.Setenv("GIT_API_URL", tt.apiURL)
			t.Setenv("GIT_REPOSITORY", tt.want.Repository)
			t.Setenv("GIT_TOKEN", tt.want.GitToken)
			t.Setenv("SERVICE_TOKEN", tt.want.ServiceToken)
			t.Setenv("LISTEN_ADDR", tt.listenAddr)
			if tt.listenAddr == "" {
				if err := os.Unsetenv("LISTEN_ADDR"); err != nil {
					t.Fatalf("unset LISTEN_ADDR: %v", err)
				}
			}

			got, err := Load()
			if err != nil || got != tt.want {
				t.Fatalf("Load() = %+v, %v; want %+v, nil", got, err, tt.want)
			}
		})
	}
}

func TestLoadRejectsInvalidEnvironment(t *testing.T) {
	t.Setenv("GIT_PROVIDER", "gitlab")
	t.Setenv("GIT_API_URL", "https://gitlab.example.com/api/v4")
	t.Setenv("GIT_REPOSITORY", "platform/data/nifi-flows")
	t.Setenv("GIT_TOKEN", "test-git-token")
	t.Setenv("SERVICE_TOKEN", "test-service-token")
	t.Setenv("LISTEN_ADDR", ":8080")

	const providerError = "GIT_PROVIDER must be github or gitlab"
	const urlError = "GIT_API_URL must be an HTTPS API base URL without credentials, query, or fragment"
	const repositoryError = "GIT_REPOSITORY must be a full repository path"
	const tokenError = "GIT_TOKEN and SERVICE_TOKEN are required"

	tests := []struct {
		name      string
		variable  string
		value     string
		wantError string
	}{
		{"unsupported provider", "GIT_PROVIDER", "bitbucket", providerError},
		{"empty provider", "GIT_PROVIDER", "", providerError},
		{"malformed URL", "GIT_API_URL", "https://gitlab.example.com/%zz", urlError},
		{"empty URL", "GIT_API_URL", "", urlError},
		{"non-HTTPS URL", "GIT_API_URL", "http://gitlab.example.com/api/v4", urlError},
		{"URL without host", "GIT_API_URL", "https:///api/v4", urlError},
		{"URL with port but without hostname", "GIT_API_URL", "https://:443/api/v4", urlError},
		{"URL with credentials", "GIT_API_URL", "https://user:pass@gitlab.example.com/api/v4", urlError},
		{"URL with query", "GIT_API_URL", "https://gitlab.example.com/api/v4?scope=api", urlError},
		{"URL with empty query", "GIT_API_URL", "https://gitlab.example.com/api/v4?", urlError},
		{"URL with fragment", "GIT_API_URL", "https://gitlab.example.com/api/v4#branches", urlError},
		{"empty repository", "GIT_REPOSITORY", "", repositoryError},
		{"repository without owner", "GIT_REPOSITORY", "nifi-flows", repositoryError},
		{"empty Git token", "GIT_TOKEN", "", tokenError},
		{"blank Git token", "GIT_TOKEN", " \t ", tokenError},
		{"empty service token", "SERVICE_TOKEN", "", tokenError},
		{"blank service token", "SERVICE_TOKEN", "   ", tokenError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(tt.variable, tt.value)
			got, err := Load()
			if err == nil || err.Error() != tt.wantError || got != (Settings{}) {
				t.Errorf("Load() with %s=%q = %+v, %v; want empty settings and error %q", tt.variable, tt.value, got, err, tt.wantError)
			}
		})
	}
}
