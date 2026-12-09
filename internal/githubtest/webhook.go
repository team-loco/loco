package githubtest

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/google/uuid"
)

// WebhookSecret signs the deliveries Push sends; the API under test reads it as LOCO_GITHUB_WEBHOOK_SECRET.
const WebhookSecret = "synthetic-webhook-secret"

// PushEvent is a push to a branch of a repository an installation reads.
type PushEvent struct {
	InstallationID int64
	Repository     string
	Branch         string
	SHA            string
	// Login is the pusher's GitHub login.
	Login string
}

// Push sends the API at apiURL a signed delivery of the push, as GitHub delivers one for the
// installation, and returns the status the API answered.
func Push(ctx context.Context, apiURL string, push PushEvent) (int, error) {
	body, err := json.Marshal(map[string]any{
		"ref":          "refs/heads/" + push.Branch,
		"after":        push.SHA,
		"head_commit":  map[string]any{"id": push.SHA, messageField: "synthetic push"},
		"repository":   map[string]any{"full_name": push.Repository},
		"installation": map[string]any{"id": push.InstallationID},
		"sender":       map[string]any{loginField: push.Login},
	})
	if err != nil {
		return 0, fmt.Errorf("encode push: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL+"/github/webhook", bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("build push delivery: %w", err)
	}
	mac := hmac.New(sha256.New, []byte(WebhookSecret))
	mac.Write(body)
	req.Header.Set("X-Github-Event", "push")
	req.Header.Set("X-Github-Delivery", uuid.NewString())
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("deliver push: %w", err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, nil
}
