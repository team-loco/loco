package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"testing"
)

func setGitHubEnv(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	t.Setenv("LOCO_GITHUB_APP_ID", "42")
	t.Setenv("LOCO_GITHUB_APP_SLUG", "loco")
	t.Setenv("LOCO_GITHUB_APP_PRIVATE_KEY", string(pemKey))
	t.Setenv("LOCO_GITHUB_CLIENT_ID", "Iv1.client")
	t.Setenv("LOCO_GITHUB_CLIENT_SECRET", "secret")
	return key
}

func TestGitHubIsOffWithoutAnApp(t *testing.T) {
	clearAPIConfigEnv(t)
	if got := newAPIConfig().GitHub; got != nil {
		t.Fatalf("GitHub = %+v, want nil", got)
	}
}

func TestGitHubReadsTheApp(t *testing.T) {
	clearAPIConfigEnv(t)
	key := setGitHubEnv(t)
	t.Setenv("LOCO_GITHUB_API_URL", "https://ghe.example.test/api/v3/")
	got := newAPIConfig().GitHub
	if got == nil || got.AppID != 42 || got.AppSlug != "loco" || got.ClientID != "Iv1.client" ||
		got.ClientSecret != "secret" || !got.PrivateKey.Equal(key) {
		t.Fatalf("GitHub = %+v", got)
	}
	if got.APIURL != "https://ghe.example.test/api/v3" || got.WebURL != defaultGitHubURL {
		t.Fatalf("URLs = %s and %s", got.APIURL, got.WebURL)
	}
}

func TestGitHubReadsTheWebhookSecret(t *testing.T) {
	clearAPIConfigEnv(t)
	setGitHubEnv(t)
	if got := newAPIConfig().GitHub.WebhookSecret; got != "" {
		t.Fatalf("WebhookSecret without the setting = %q, want empty", got)
	}
	t.Setenv("LOCO_GITHUB_WEBHOOK_SECRET", "hook-secret")
	if got := newAPIConfig().GitHub.WebhookSecret; got != "hook-secret" {
		t.Fatalf("WebhookSecret = %q", got)
	}
}

func TestGitHubWebhookSecretNeedsTheApp(t *testing.T) {
	clearAPIConfigEnv(t)
	t.Setenv("LOCO_GITHUB_WEBHOOK_SECRET", "hook-secret")
	if err := panicValue(t, func() { newAPIConfig() }); !errors.Is(err, errGitHubWebhook) {
		t.Errorf("panic = %v, want %v", err, errGitHubWebhook)
	}
}

func TestGitHubPanicsOnInvalidConfiguration(t *testing.T) {
	tests := []struct {
		name  string
		unset string
		env   map[string]string
		want  error
	}{
		{name: "missing client secret", unset: "LOCO_GITHUB_CLIENT_SECRET", want: errGitHubPartial},
		{name: "missing app id", unset: "LOCO_GITHUB_APP_ID", want: errGitHubPartial},
		{
			name: "key not PEM",
			env:  map[string]string{"LOCO_GITHUB_APP_PRIVATE_KEY": "not a key"},
			want: errGitHubPrivateKey,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearAPIConfigEnv(t)
			setGitHubEnv(t)
			if tt.unset != "" {
				t.Setenv(tt.unset, "")
			}
			for name, value := range tt.env {
				t.Setenv(name, value)
			}
			if err := panicValue(t, func() { newAPIConfig() }); !errors.Is(err, tt.want) {
				t.Errorf("panic = %v, want %v", err, tt.want)
			}
		})
	}
}
