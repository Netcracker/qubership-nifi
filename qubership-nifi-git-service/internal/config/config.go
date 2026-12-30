// Package config loads and validates the Git service settings.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
)

// Settings holds the Git connection, authentication, listener, batch import, and monitoring settings.
type Settings struct {
	Provider          string
	APIURL            string
	Repository        string
	GitToken          string
	ServiceToken      string
	ListenAddr        string
	BatchArchiveRoot  string
	BatchArchiveSize  int
	BatchFlowSize     int
	MonitoringEnabled bool
}

// Load reads and validates settings from environment variables and credential files.
func Load() (Settings, error) {
	cfg := Settings{
		Provider:   os.Getenv("GIT_PROVIDER"),
		APIURL:     strings.TrimRight(os.Getenv("GIT_API_URL"), "/"),
		Repository: os.Getenv("GIT_REPOSITORY"),
		ListenAddr: os.Getenv("LISTEN_ADDR"),
	}
	if cfg.Provider != "github" && cfg.Provider != "gitlab" {
		return Settings{}, errors.New("GIT_PROVIDER must be github or gitlab")
	}
	endpoint, err := url.Parse(cfg.APIURL)
	if err != nil || endpoint.Hostname() == "" || endpoint.Scheme != "https" ||
		endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery || endpoint.Fragment != "" {
		return Settings{}, errors.New("GIT_API_URL must be an HTTPS API base URL without credentials, query, or fragment")
	}
	if !entity.ValidRepository(cfg.Provider, cfg.Repository) {
		return Settings{}, errors.New("GIT_REPOSITORY must be a full repository path")
	}
	cfg.GitToken, err = readToken("GIT_TOKEN_PATH", "/run/secrets/git-service/git-token")
	if err != nil {
		return Settings{}, err
	}
	cfg.ServiceToken, err = readToken("SERVICE_TOKEN_PATH", "/run/secrets/git-service/service-token")
	if err != nil {
		return Settings{}, err
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = ":8080"
	}
	cfg.BatchArchiveRoot = "nifi/versioned-flows"
	if root, present := os.LookupEnv("BATCH_ARCHIVE_ROOT"); present {
		cfg.BatchArchiveRoot = root
	}
	if cfg.BatchArchiveRoot != "/" && !entity.ValidArchivePath(cfg.BatchArchiveRoot) {
		return Settings{}, errors.New("BATCH_ARCHIVE_ROOT must be / or a safe relative ZIP directory")
	}
	cfg.BatchArchiveSize = 25 << 20
	if size, present := os.LookupEnv("BATCH_ARCHIVE_SIZE"); present {
		cfg.BatchArchiveSize, err = strconv.Atoi(size)
		if err != nil || cfg.BatchArchiveSize <= 0 || cfg.BatchArchiveSize > entity.MaxBatchArchiveSize {
			return Settings{}, fmt.Errorf("BATCH_ARCHIVE_SIZE must be between 1 and %d bytes", entity.MaxBatchArchiveSize)
		}
	}
	cfg.BatchFlowSize = entity.DefaultBatchFlowSize
	if size, present := os.LookupEnv("BATCH_FLOW_SIZE"); present {
		cfg.BatchFlowSize, err = strconv.Atoi(size)
		if err != nil || cfg.BatchFlowSize <= 0 || cfg.BatchFlowSize > entity.MaxBatchFlowSize {
			return Settings{}, fmt.Errorf("BATCH_FLOW_SIZE must be between 1 and %d bytes", entity.MaxBatchFlowSize)
		}
	}
	if enabled, present := os.LookupEnv("MONITORING_ENABLED"); present {
		cfg.MonitoringEnabled, err = strconv.ParseBool(enabled)
		if err != nil {
			return Settings{}, errors.New("MONITORING_ENABLED must be a boolean")
		}
	}
	return cfg, nil
}

func readToken(pathEnv, defaultPath string) (string, error) {
	path := os.Getenv(pathEnv)
	if path == "" {
		path = defaultPath
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read %s: %w", pathEnv, err)
	}
	if strings.TrimSpace(string(data)) == "" {
		return "", fmt.Errorf("%s must point to a nonempty token file", pathEnv)
	}
	return string(data), nil
}
