// Package config loads and validates the Git service settings.
package config

import (
	"errors"
	"net/url"
	"os"
	"strings"

	"github.com/Netcracker/qubership-nifi/qubership-nifi-git-service/internal/entity"
)

// Settings holds the connection, authentication, and listener settings for the service.
type Settings struct {
	Provider     string
	APIURL       string
	Repository   string
	GitToken     string
	ServiceToken string
	ListenAddr   string
}

// Load validates settings from environment variables and defaults the listen address to :8080.
func Load() (Settings, error) {
	cfg := Settings{
		Provider:     os.Getenv("GIT_PROVIDER"),
		APIURL:       strings.TrimRight(os.Getenv("GIT_API_URL"), "/"),
		Repository:   os.Getenv("GIT_REPOSITORY"),
		GitToken:     os.Getenv("GIT_TOKEN"),
		ServiceToken: os.Getenv("SERVICE_TOKEN"),
		ListenAddr:   os.Getenv("LISTEN_ADDR"),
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
	if strings.TrimSpace(cfg.GitToken) == "" || strings.TrimSpace(cfg.ServiceToken) == "" {
		return Settings{}, errors.New("GIT_TOKEN and SERVICE_TOKEN are required")
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = ":8080"
	}
	return cfg, nil
}
