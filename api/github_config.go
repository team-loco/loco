package main

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"

	"github.com/team-loco/loco/api/pkg/githubapp"
	"github.com/team-loco/loco/internal/envconfig"
)

const (
	defaultGitHubAPIURL = "https://api.github.com"
	defaultGitHubURL    = "https://github.com"
)

var (
	errGitHubPartial    = errors.New("LOCO_GITHUB_APP_* and LOCO_GITHUB_CLIENT_* must be set together")
	errGitHubPrivateKey = errors.New("LOCO_GITHUB_APP_PRIVATE_KEY is not a PEM RSA private key")
	errGitHubWebhook    = errors.New("LOCO_GITHUB_WEBHOOK_SECRET needs the LOCO_GITHUB_APP_* settings")
)

// newGitHubConfig reads the GitHub App; nil turns GitHub features off.
func newGitHubConfig() *githubapp.Config {
	values := map[string]string{}
	for _, name := range []string{
		"LOCO_GITHUB_APP_ID", "LOCO_GITHUB_APP_SLUG", "LOCO_GITHUB_APP_PRIVATE_KEY",
		"LOCO_GITHUB_CLIENT_ID", "LOCO_GITHUB_CLIENT_SECRET",
	} {
		if value := envconfig.String(name, ""); value != "" {
			values[name] = value
		}
	}
	webhookSecret := envconfig.String("LOCO_GITHUB_WEBHOOK_SECRET", "")
	if len(values) == 0 {
		if webhookSecret != "" {
			panic(errGitHubWebhook)
		}
		return nil
	}
	if len(values) != 5 {
		panic(errGitHubPartial)
	}
	return &githubapp.Config{
		AppID:         envconfig.PositiveInt64("LOCO_GITHUB_APP_ID", 0),
		AppSlug:       values["LOCO_GITHUB_APP_SLUG"],
		PrivateKey:    parseGitHubKey(values["LOCO_GITHUB_APP_PRIVATE_KEY"]),
		ClientID:      values["LOCO_GITHUB_CLIENT_ID"],
		ClientSecret:  values["LOCO_GITHUB_CLIENT_SECRET"],
		APIURL:        strings.TrimSuffix(envconfig.String("LOCO_GITHUB_API_URL", defaultGitHubAPIURL), "/"),
		WebURL:        strings.TrimSuffix(envconfig.String("LOCO_GITHUB_URL", defaultGitHubURL), "/"),
		WebhookSecret: webhookSecret,
	}
}

// parseGitHubKey reads the PKCS #1 key GitHub issues, or the same key as PKCS #8.
func parseGitHubKey(raw string) *rsa.PrivateKey {
	block, _ := pem.Decode([]byte(raw))
	if block == nil {
		panic(errGitHubPrivateKey)
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		panic(fmt.Errorf("%w: %w", errGitHubPrivateKey, err))
	}
	key, isRSA := parsed.(*rsa.PrivateKey)
	if !isRSA {
		panic(errGitHubPrivateKey)
	}
	return key
}
