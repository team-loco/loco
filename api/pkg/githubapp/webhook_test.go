package githubapp_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/team-loco/loco/api/pkg/githubapp"
)

func sign(secret, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestValidSignature(t *testing.T) {
	secret := []byte("webhook-secret")
	body := []byte(`{"ref":"refs/heads/main"}`)
	cases := []struct {
		name      string
		secret    []byte
		body      []byte
		signature string
		valid     bool
	}{
		{"signed with the secret", secret, body, sign(secret, body), true},
		{"signed with another secret", secret, body, sign([]byte("other"), body), false},
		{"body changed after signing", secret, []byte(`{"ref":"refs/heads/prod"}`), sign(secret, body), false},
		{"no signature", secret, body, "", false},
		{"sha1 signature", secret, body, "sha1=" + sign(secret, body)[len("sha256="):], false},
		{"not hex", secret, body, "sha256=zz", false},
		{"truncated", secret, body, sign(secret, body)[:20], false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := githubapp.ValidSignature(c.secret, c.body, c.signature); got != c.valid {
				t.Fatalf("ValidSignature = %v, want %v", got, c.valid)
			}
		})
	}
}

func TestPushBranch(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		branch  string
		ok      bool
	}{
		{"branch push", `{"ref":"refs/heads/main","head_commit":{"message":"m"}}`, "main", true},
		{"nested branch", `{"ref":"refs/heads/release/v2","head_commit":{"message":"m"}}`, "release/v2", true},
		{"tag push", `{"ref":"refs/tags/v1","head_commit":{"message":"m"}}`, "", false},
		{"deleted branch", `{"ref":"refs/heads/main","deleted":true,"head_commit":null}`, "", false},
		{"no head commit", `{"ref":"refs/heads/main"}`, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var push githubapp.Push
			if err := json.Unmarshal([]byte(c.payload), &push); err != nil {
				t.Fatal(err)
			}
			branch, ok := push.Branch()
			if branch != c.branch || ok != c.ok {
				t.Fatalf("Branch() = %q, %v; want %q, %v", branch, ok, c.branch, c.ok)
			}
		})
	}
}
