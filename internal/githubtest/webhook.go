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

// WebhookSecret signs the deliveries Push and DeliverPullRequest send; the API under test reads it as
// LOCO_GITHUB_WEBHOOK_SECRET.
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
		refField:       "refs/heads/" + push.Branch,
		"after":        push.SHA,
		"head_commit":  map[string]any{"id": push.SHA, messageField: "synthetic push"},
		"repository":   map[string]any{fullNameField: push.Repository},
		"installation": map[string]any{"id": push.InstallationID},
		"sender":       map[string]any{loginField: push.Login},
	})
	if err != nil {
		return 0, fmt.Errorf("encode push: %w", err)
	}
	return deliver(ctx, apiURL, "push", body)
}

// PullRequestEvent is a pull_request event of a repository an installation reads.
type PullRequestEvent struct {
	InstallationID int64
	Repository     string
	Number         int32
	// Action is what happened to the pull request, such as opened or closed.
	Action string
	Login  string
}

// DeliverPullRequest sends the API at apiURL a signed delivery of the pull_request event and returns the
// status the API answered.
func DeliverPullRequest(ctx context.Context, apiURL string, event PullRequestEvent) (int, error) {
	body, err := json.Marshal(map[string]any{
		"action":       event.Action,
		"number":       event.Number,
		"repository":   map[string]any{fullNameField: event.Repository},
		"installation": map[string]any{"id": event.InstallationID},
		"sender":       map[string]any{loginField: event.Login},
	})
	if err != nil {
		return 0, fmt.Errorf("encode pull request event: %w", err)
	}
	return deliver(ctx, apiURL, "pull_request", body)
}

func deliver(ctx context.Context, apiURL, event string, body []byte) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL+"/github/webhook", bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("build %s delivery: %w", event, err)
	}
	mac := hmac.New(sha256.New, []byte(WebhookSecret))
	mac.Write(body)
	req.Header.Set("X-Github-Event", event)
	req.Header.Set("X-Github-Delivery", uuid.NewString())
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("deliver %s: %w", event, err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, nil
}
