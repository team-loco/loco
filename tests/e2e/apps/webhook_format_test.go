package apps

import (
	"testing"

	webhookv1 "github.com/team-loco/loco/gen/go/loco/webhook/v1"
)

// TestWebhookFormatFollowsTheURL checks the format the API reports for Slack, Discord and other receiver URLs. The
// webhooks subscribe to an event the tenant never records, so nothing is sent to Slack or Discord.
func TestWebhookFormatFollowsTheURL(t *testing.T) {
	t.Parallel()
	tenant := p.NewTenant(t)
	want := map[string]webhookv1.WebhookFormat{
		"https://hooks.slack.com/services/T0000/B0000/loco-e2e":   webhookv1.WebhookFormat_WEBHOOK_FORMAT_SLACK,
		"https://discord.com/api/webhooks/1/loco-e2e":             webhookv1.WebhookFormat_WEBHOOK_FORMAT_DISCORD,
		"https://discord.com/api/webhooks/1/loco-e2e-slack/slack": webhookv1.WebhookFormat_WEBHOOK_FORMAT_SLACK,
		"https://hooks.invalid/loco-e2e-format":                   webhookv1.WebhookFormat_WEBHOOK_FORMAT_GENERIC,
	}
	for url, format := range want {
		created, err := p.User.Webhook.CreateWebhook(t.Context(), &webhookv1.CreateWebhookRequest{
			WorkspaceId: tenant.ID, Url: url, EventTypes: []string{"job.run.missed"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := created.GetWebhook().GetFormat(); got != format {
			t.Errorf("CreateWebhook(%s) format = %s, want %s", url, got, format)
		}
	}
	listed, err := p.User.Webhook.ListWebhooks(t.Context(), &webhookv1.ListWebhooksRequest{WorkspaceId: tenant.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.GetWebhooks()) != len(want) {
		t.Fatalf("listed %d webhooks, want %d", len(listed.GetWebhooks()), len(want))
	}
	for _, hook := range listed.GetWebhooks() {
		if hook.GetFormat() != want[hook.GetUrl()] {
			t.Errorf("ListWebhooks format of %s = %s, want %s", hook.GetUrl(), hook.GetFormat(), want[hook.GetUrl()])
		}
	}
}
