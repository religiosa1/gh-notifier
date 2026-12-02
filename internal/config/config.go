// Package config reads the configuration from environment variables.
package config

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/religiosa1/gh-notifier/internal/auth"
	"github.com/religiosa1/gh-notifier/internal/notify"
)

type Config struct {
	ListenAddr string
	DBPath     string
	Auth       auth.Config
	Watcher    Watcher
}

// Watcher is the polling and notification setup; the dev server uses it too.
// The poll interval is a setting in the DB, changed on the settings page.
type Watcher struct {
	GitHubToken string
	Notifier    notify.Multi
}

// Load reads the configuration from the environment.
func Load() (Config, error) {
	cfg := Config{
		ListenAddr: cmp.Or(os.Getenv("GHN_LISTEN_ADDR"), "127.0.0.1:8080"),
		DBPath:     cmp.Or(os.Getenv("GHN_DB_PATH"), "gh-notifier.db"),
		Auth: auth.Config{
			Issuer:       os.Getenv("GHN_OIDC_ISSUER"),
			ClientID:     os.Getenv("GHN_OIDC_CLIENT_ID"),
			ClientSecret: os.Getenv("GHN_OIDC_CLIENT_SECRET"),
			BaseURL:      os.Getenv("GHN_BASE_URL"),
			AllowedGroup: os.Getenv("GHN_ALLOWED_GROUP"),
		},
	}
	var errs []error
	for name, value := range map[string]string{
		"GHN_OIDC_ISSUER":        cfg.Auth.Issuer,
		"GHN_OIDC_CLIENT_ID":     cfg.Auth.ClientID,
		"GHN_OIDC_CLIENT_SECRET": cfg.Auth.ClientSecret,
		"GHN_BASE_URL":           cfg.Auth.BaseURL,
	} {
		if value == "" {
			errs = append(errs, fmt.Errorf("%s is required", name))
		}
	}
	var err error
	cfg.Watcher, err = LoadWatcher()
	if len(cfg.Watcher.Notifier) == 0 {
		errs = append(errs, errors.New("no notifier configured: set GHN_GOTIFY_URL and GHN_GOTIFY_TOKEN"))
	}
	return cfg, errors.Join(append(errs, err)...)
}

// LoadWatcher reads the watcher part of the configuration; Notifier is
// empty if none is configured.
func LoadWatcher() (Watcher, error) {
	cfg := Watcher{GitHubToken: os.Getenv("GHN_GITHUB_TOKEN")}
	var errs []error
	if cfg.GitHubToken == "" {
		errs = append(errs, errors.New("GHN_GITHUB_TOKEN is required"))
	}
	if url, token := os.Getenv("GHN_GOTIFY_URL"), os.Getenv("GHN_GOTIFY_TOKEN"); url != "" || token != "" {
		priority := 5
		if value := os.Getenv("GHN_GOTIFY_PRIORITY"); value != "" {
			var err error
			if priority, err = strconv.Atoi(value); err != nil {
				errs = append(errs, fmt.Errorf("invalid GHN_GOTIFY_PRIORITY: %w", err))
			}
		}
		if url == "" || token == "" {
			errs = append(errs, errors.New("GHN_GOTIFY_URL and GHN_GOTIFY_TOKEN must be set together"))
		}
		cfg.Notifier = append(cfg.Notifier, notify.NewGotify(url, token, priority))
	}
	return cfg, errors.Join(errs...)
}
