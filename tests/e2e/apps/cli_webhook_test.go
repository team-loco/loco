package apps

import (
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"

	webhookv1 "github.com/team-loco/loco/gen/go/loco/webhook/v1"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
)

// TestCLIWebhook creates, changes, rotates, reads the deliveries of and deletes a webhook with the CLI.
func TestCLIWebhook(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	dir := t.TempDir()
	const url, event = "https://hooks.invalid/loco-e2e-cli", "workspace.updated"

	var created webhookv1.CreateWebhookResponse
	createJSON := w.MustLoco(t, dir, "webhook", "create", url, "--name", "cli", "--events", event, "-o", "json").Stdout
	if err := protojson.Unmarshal([]byte(createJSON), &created); err != nil {
		t.Fatalf("webhook create -o json=%q: %v", createJSON, err)
	}
	id, secret := created.GetWebhook().GetId(), created.GetSecret()
	if id == "" || !strings.HasPrefix(secret, "whsec_") {
		t.Fatalf("webhook create returned id %q and secret %q", id, secret)
	}

	listed := w.MustLoco(t, dir, "webhook", "list").Stdout
	if !strings.Contains(listed, id) || strings.Contains(listed, secret) {
		t.Errorf("webhook list does not show the webhook without its secret:\n%s", listed)
	}

	updated := w.MustLoco(t, dir, "webhook", "update", id, "--name", "renamed").Stdout
	for _, want := range []string{"Name: renamed", "URL: " + url, "Events: " + event} {
		if !strings.Contains(updated, want) {
			t.Errorf("webhook update lacks %q:\n%s", want, updated)
		}
	}

	rotated := w.MustLoco(t, dir, "webhook", "rotate-secret", id, "--grace-period", "1h").Stdout
	if !strings.Contains(rotated, "Secret: whsec_") || strings.Contains(rotated, secret) {
		t.Errorf("webhook rotate-secret did not print a new secret:\n%s", rotated)
	}

	if _, err := p.User.Workspace.UpdateWorkspace(t.Context(), &workspacev1.UpdateWorkspaceRequest{
		WorkspaceId: w.ID, Description: new("cli webhook"),
	}); err != nil {
		t.Fatal(err)
	}
	if out := w.MustLoco(t, dir, "webhook", "deliveries", id).Stdout; !strings.Contains(out, event) {
		t.Errorf("webhook deliveries lacks %s:\n%s", event, out)
	}

	w.MustLoco(t, dir, "webhook", "delete", id, "--yes")
	if out := w.MustLoco(t, dir, "webhook", "list").Stdout; strings.Contains(out, id) {
		t.Errorf("webhook list still shows the deleted webhook:\n%s", out)
	}
}
