package webhooks_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/webhooks"
)

const webURL = "https://loco.example.com/"

func TestFormatForPicksTheReceiversFormat(t *testing.T) {
	tests := map[string]webhooks.Format{
		"https://hooks.slack.com/services/T000/B000/XXXX":                      webhooks.FormatSlack,
		"https://HOOKS.slack.com/services/T000/B000/XXXX":                      webhooks.FormatSlack,
		"https://hooks.slack-gov.com/services/T000/B000/XXXX":                  webhooks.FormatSlack,
		"https://hooks.slack.com/triggers/T000/123/abc":                        webhooks.FormatGeneric,
		"https://discord.com/api/webhooks/123456/tok-en_1":                     webhooks.FormatDiscord,
		"https://discordapp.com/api/webhooks/123456/token":                     webhooks.FormatDiscord,
		"https://canary.discord.com/api/v10/webhooks/123456/token?thread_id=9": webhooks.FormatDiscord,
		"https://discord.com/api/webhooks/123456/token/slack":                  webhooks.FormatSlack,
		"https://discord.com/api/webhooks/123456/token/github":                 webhooks.FormatGeneric,
		"https://discord.com/channels/1/2":                                     webhooks.FormatGeneric,
		"https://hooks.example.com/loco":                                       webhooks.FormatGeneric,
		"https://evil.test/services/hooks.slack.com":                           webhooks.FormatGeneric,
		"https://hooks.slack.com.evil.test/services/T/B/X":                     webhooks.FormatGeneric,
	}
	for url, want := range tests {
		if got := webhooks.FormatFor(url); got != want {
			t.Errorf("FormatFor(%q) = %s, want %s", url, got, want)
		}
	}
}

func deployFailedRow() genDb.GetWebhookDeliveryPayloadRow {
	org := uuid.MustParse("00000000-0000-4000-8000-000000000001")
	workspace := uuid.MustParse("00000000-0000-4000-8000-000000000002")
	resource := uuid.MustParse("00000000-0000-4000-8000-000000000003")
	environment := uuid.MustParse("00000000-0000-4000-8000-000000000004")
	return genDb.GetWebhookDeliveryPayloadRow{
		Type: events.DeploymentFailed, OrgID: &org, WorkspaceID: &workspace, ResourceID: &resource,
		EnvironmentID: &environment, Severity: "error", Region: "us-ca-1", ResourceName: "web",
		EnvironmentName: "production", Reason: "health_check_failing",
		Message: "The health check at /healthz <failed> & timed out.",
		Data:    []byte(`{}`), InitiatorName: "Ada Owner", RecordedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
}

func TestRenderWritesChatMessages(t *testing.T) {
	failed := deployFailedRow()
	testEvent := genDb.GetWebhookDeliveryPayloadRow{
		Type: audit.WebhookTest, Severity: "normal", Data: []byte(`{}`), SourceEmail: "ada@acme.test",
		RecordedAt: failed.RecordedAt,
	}
	cluster := uuid.MustParse("00000000-0000-4000-8000-000000000005")
	silent := genDb.GetWebhookDeliveryPayloadRow{
		Type: events.ClusterSilent, Severity: "normal", Region: "us-ca-1", SubjectType: new(events.SubjectCluster),
		SubjectID: &cluster, Data: []byte(`{"name":"lke-west","silentSeconds":600}`), RecordedAt: failed.RecordedAt,
	}
	resourceLink := "https://loco.example.com/org/00000000-0000-4000-8000-000000000001/wks/" +
		"00000000-0000-4000-8000-000000000002/resource/00000000-0000-4000-8000-000000000003" +
		"?env=00000000-0000-4000-8000-000000000004"
	tests := []struct {
		name   string
		format webhooks.Format
		row    genDb.GetWebhookDeliveryPayloadRow
		webURL string
		want   string
	}{
		{
			name: "slack deploy failed", format: webhooks.FormatSlack, row: failed, webURL: webURL,
			want: `{"text":":red_circle: *Deploy failed: web in us-ca-1 (production)*\n` +
				`The health check at /healthz &lt;failed&gt; &amp; timed out.\nReason: ` + "`health_check_failing`" +
				`\nBy Ada Owner\n<` + resourceLink + `|Open in Loco>"}`,
		},
		{
			name: "discord deploy failed", format: webhooks.FormatDiscord, row: failed, webURL: webURL,
			want: `{"embeds":[{"title":"Deploy failed: web in us-ca-1 (production)",` +
				`"description":"The health check at /healthz <failed> & timed out.","url":"` + resourceLink + `",` +
				`"color":15026253,"timestamp":"2026-01-02T03:04:05Z",` +
				`"fields":[{"name":"Reason","value":"` + "`health_check_failing`" + `","inline":true}],` +
				`"footer":{"text":"By Ada Owner"}}]}`,
		},
		{
			name: "slack test event without a dashboard", format: webhooks.FormatSlack, row: testEvent,
			want: `{"text":"*Test event*\nBy ada@acme.test"}`,
		},
		{
			name: "discord cluster silent", format: webhooks.FormatDiscord, row: silent, webURL: webURL,
			want: `{"embeds":[{"title":"Cluster silent: lke-west in us-ca-1",` +
				`"url":"https://loco.example.com/system/clusters/00000000-0000-4000-8000-000000000005",` +
				`"color":9145752,"timestamp":"2026-01-02T03:04:05Z"}]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := webhooks.Render(tt.format, tt.row, tt.webURL)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Fatalf("Render =\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

func TestRenderGenericIsTheEventPayload(t *testing.T) {
	row := deployFailedRow()
	got, err := webhooks.Render(webhooks.FormatGeneric, row, webURL)
	if err != nil {
		t.Fatal(err)
	}
	want, err := webhooks.Body(row)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("generic = %s, want the event payload %s", got, want)
	}
}
