package config

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestLoad(t *testing.T) {
	clearOptionalEnvironment(t)
	tests := []struct {
		name        string
		apiURL      string
		listenAddr  string
		archiveRoot string
		archiveSize string
		flowSize    string
		monitoring  string
		want        Settings
	}{
		{
			name:        "github with custom listen address and batch archive settings",
			apiURL:      "https://github.example.com/api/v3///",
			listenAddr:  ":9090",
			archiveRoot: "custom/flows",
			archiveSize: "52428800",
			flowSize:    "100663296",
			monitoring:  "true",
			want: Settings{
				Provider:          "github",
				APIURL:            "https://github.example.com/api/v3",
				Repository:        "owner/repo",
				GitToken:          "github-git-token",
				ServiceToken:      "github-service-token",
				ListenAddr:        ":9090",
				BatchArchiveRoot:  "custom/flows",
				BatchArchiveSize:  52428800,
				BatchFlowSize:     100663296,
				MonitoringEnabled: true,
			},
		},
		{
			name:   "gitlab with default listen address",
			apiURL: "https://gitlab.example.com/api/v4",
			want: Settings{
				Provider:         "gitlab",
				APIURL:           "https://gitlab.example.com/api/v4",
				Repository:       "platform/data/nifi-flows",
				GitToken:         "gitlab-git-token",
				ServiceToken:     "gitlab-service-token",
				ListenAddr:       ":8080",
				BatchArchiveRoot: "nifi/versioned-flows",
				BatchArchiveSize: 26214400,
				BatchFlowSize:    67108864,
			},
		},
		{
			name:        "explicit archive root and smallest positive size limit",
			apiURL:      "https://gitlab.example.com/api/v4",
			archiveRoot: "/",
			archiveSize: "1",
			flowSize:    "1",
			monitoring:  "false",
			want: Settings{
				Provider:         "gitlab",
				APIURL:           "https://gitlab.example.com/api/v4",
				Repository:       "platform/data/nifi-flows",
				GitToken:         "gitlab-git-token",
				ServiceToken:     "gitlab-service-token",
				ListenAddr:       ":8080",
				BatchArchiveRoot: "/",
				BatchArchiveSize: 1,
				BatchFlowSize:    1,
			},
		},
		{
			name:        "largest archive and flow size limits",
			apiURL:      "https://gitlab.example.com/api/v4",
			archiveSize: strconv.Itoa(math.MaxInt - (64 << 10)),
			flowSize:    strconv.Itoa(math.MaxInt - 1),
			want: Settings{
				Provider:         "gitlab",
				APIURL:           "https://gitlab.example.com/api/v4",
				Repository:       "platform/data/nifi-flows",
				GitToken:         "gitlab-git-token",
				ServiceToken:     "gitlab-service-token",
				ListenAddr:       ":8080",
				BatchArchiveRoot: "nifi/versioned-flows",
				BatchArchiveSize: math.MaxInt - (64 << 10),
				BatchFlowSize:    math.MaxInt - 1,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("GIT_PROVIDER", tt.want.Provider)
			t.Setenv("GIT_API_URL", tt.apiURL)
			t.Setenv("GIT_REPOSITORY", tt.want.Repository)
			setTokenFile(t, "GIT_TOKEN_PATH", tt.want.GitToken)
			setTokenFile(t, "SERVICE_TOKEN_PATH", tt.want.ServiceToken)
			t.Setenv("LISTEN_ADDR", tt.listenAddr)
			if tt.archiveRoot != "" {
				t.Setenv("BATCH_ARCHIVE_ROOT", tt.archiveRoot)
			}
			if tt.archiveSize != "" {
				t.Setenv("BATCH_ARCHIVE_SIZE", tt.archiveSize)
			}
			if tt.flowSize != "" {
				t.Setenv("BATCH_FLOW_SIZE", tt.flowSize)
			}
			if tt.monitoring != "" {
				t.Setenv("MONITORING_ENABLED", tt.monitoring)
			}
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
	clearOptionalEnvironment(t)
	t.Setenv("GIT_PROVIDER", "gitlab")
	t.Setenv("GIT_API_URL", "https://gitlab.example.com/api/v4")
	t.Setenv("GIT_REPOSITORY", "platform/data/nifi-flows")
	setTokenFile(t, "GIT_TOKEN_PATH", "test-git-token")
	setTokenFile(t, "SERVICE_TOKEN_PATH", "test-service-token")
	t.Setenv("LISTEN_ADDR", ":8080")

	const providerError = "GIT_PROVIDER must be github or gitlab"
	const urlError = "GIT_API_URL must be an HTTPS API base URL without credentials, query, or fragment"
	const repositoryError = "GIT_REPOSITORY must be a full repository path"
	const gitTokenError = "GIT_TOKEN_PATH must point to a nonempty token file"
	const serviceTokenError = "SERVICE_TOKEN_PATH must point to a nonempty token file"
	const monitoringError = "MONITORING_ENABLED must be a boolean"
	const rootError = "BATCH_ARCHIVE_ROOT must be / or a safe relative ZIP directory"
	sizeError := fmt.Sprintf("BATCH_ARCHIVE_SIZE must be between 1 and %d bytes", math.MaxInt-(64<<10))
	flowSizeError := fmt.Sprintf("BATCH_FLOW_SIZE must be between 1 and %d bytes", math.MaxInt-1)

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
		{"empty Git token", "GIT_TOKEN_PATH", "", gitTokenError},
		{"blank Git token", "GIT_TOKEN_PATH", " \t ", gitTokenError},
		{"empty service token", "SERVICE_TOKEN_PATH", "", serviceTokenError},
		{"blank service token", "SERVICE_TOKEN_PATH", "   ", serviceTokenError},
		{"empty archive root", "BATCH_ARCHIVE_ROOT", "", rootError},
		{"absolute archive root", "BATCH_ARCHIVE_ROOT", "/nifi/flows", rootError},
		{"archive root with trailing slash", "BATCH_ARCHIVE_ROOT", "nifi/flows/", rootError},
		{"archive root with empty segment", "BATCH_ARCHIVE_ROOT", "nifi//flows", rootError},
		{"current directory archive root", "BATCH_ARCHIVE_ROOT", ".", rootError},
		{"archive root with current directory", "BATCH_ARCHIVE_ROOT", "nifi/./flows", rootError},
		{"archive root with parent directory", "BATCH_ARCHIVE_ROOT", "nifi/../flows", rootError},
		{"archive root with backslash", "BATCH_ARCHIVE_ROOT", `nifi\flows`, rootError},
		{"Windows absolute archive root", "BATCH_ARCHIVE_ROOT", "C:/flows", rootError},
		{"Windows drive-relative archive root", "BATCH_ARCHIVE_ROOT", "c:flows", rootError},
		{"archive root with Git directory", "BATCH_ARCHIVE_ROOT", "nifi/.git", rootError},
		{"archive root with control character", "BATCH_ARCHIVE_ROOT", "nifi/\tflows", rootError},
		{"empty archive size", "BATCH_ARCHIVE_SIZE", "", sizeError},
		{"zero archive size", "BATCH_ARCHIVE_SIZE", "0", sizeError},
		{"negative archive size", "BATCH_ARCHIVE_SIZE", "-1", sizeError},
		{"fractional archive size", "BATCH_ARCHIVE_SIZE", "1.5", sizeError},
		{"archive size with units", "BATCH_ARCHIVE_SIZE", "1MiB", sizeError},
		{"archive size overflow", "BATCH_ARCHIVE_SIZE", "999999999999999999999", sizeError},
		{"archive size exceeds multipart-safe maximum", "BATCH_ARCHIVE_SIZE", strconv.Itoa(math.MaxInt - (64 << 10) + 1), sizeError},
		{"empty flow size", "BATCH_FLOW_SIZE", "", flowSizeError},
		{"zero flow size", "BATCH_FLOW_SIZE", "0", flowSizeError},
		{"negative flow size", "BATCH_FLOW_SIZE", "-1", flowSizeError},
		{"fractional flow size", "BATCH_FLOW_SIZE", "1.5", flowSizeError},
		{"flow size with units", "BATCH_FLOW_SIZE", "1MiB", flowSizeError},
		{"flow size overflow", "BATCH_FLOW_SIZE", "999999999999999999999", flowSizeError},
		{"flow size exceeds safe maximum", "BATCH_FLOW_SIZE", strconv.Itoa(math.MaxInt), flowSizeError},
		{"invalid monitoring flag", "MONITORING_ENABLED", "enabled", monitoringError},
		{"empty monitoring flag", "MONITORING_ENABLED", "", monitoringError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.variable == "GIT_TOKEN_PATH" || tt.variable == "SERVICE_TOKEN_PATH" {
				setTokenFile(t, tt.variable, tt.value)
			} else {
				t.Setenv(tt.variable, tt.value)
			}
			got, err := Load()
			if err == nil || err.Error() != tt.wantError || got != (Settings{}) {
				t.Errorf("Load() with %s=%q = %+v, %v; want empty settings and error %q", tt.variable, tt.value, got, err, tt.wantError)
			}
		})
	}
}

func TestLoadRejectsMissingTokenFiles(t *testing.T) {
	t.Setenv("GIT_PROVIDER", "gitlab")
	t.Setenv("GIT_API_URL", "https://gitlab.example.com/api/v4")
	t.Setenv("GIT_REPOSITORY", "platform/data/nifi-flows")
	setTokenFile(t, "GIT_TOKEN_PATH", "test-git-token")
	setTokenFile(t, "SERVICE_TOKEN_PATH", "test-service-token")

	for _, variable := range []string{"GIT_TOKEN_PATH", "SERVICE_TOKEN_PATH"} {
		t.Run(variable, func(t *testing.T) {
			t.Setenv(variable, filepath.Join(t.TempDir(), "missing"))
			got, err := Load()
			if !errors.Is(err, os.ErrNotExist) || got != (Settings{}) {
				t.Fatalf("Load() with missing %s: want empty settings and file not found error, got %v", variable, err)
			}
		})
	}
}

func setTokenFile(t *testing.T, variable, token string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(token), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(variable, path)
}

func clearOptionalEnvironment(t *testing.T) {
	t.Helper()
	for _, name := range []string{"BATCH_ARCHIVE_ROOT", "BATCH_ARCHIVE_SIZE", "BATCH_FLOW_SIZE", "MONITORING_ENABLED"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
	}
}
