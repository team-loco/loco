package webhooks_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/webhooks"
)

const (
	webURL = "https://loco.example.com/"
	region = "us-ca-1"
)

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
		EnvironmentID: &environment, Severity: "error", Region: region, ResourceName: "web",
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
		Type: events.ClusterSilent, Severity: "normal", Region: region, SubjectType: new(events.SubjectCluster),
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
			want: `{"text":"🔴 *Deploy failed: web in us-ca-1 (production)*\n` +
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
			name: "slack test event with a dashboard URL that is not absolute", format: webhooks.FormatSlack,
			row: testEvent, webURL: "loco.example.com",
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

// TestRenderNamesEveryKindOfEvent checks the Slack headline and link of event types without a recorded example.
func TestRenderNamesEveryKindOfEvent(t *testing.T) {
	org, workspace := uuid.New(), uuid.New()
	resource, environment, run := uuid.New(), uuid.New(), uuid.New()
	workspaceLink := "https://loco.example.com/org/" + org.String() + "/wks/" + workspace.String()
	resourceLink := workspaceLink + "/resource/" + resource.String() + "?env=" + environment.String()
	inResource := func(typ, severity, data string) genDb.GetWebhookDeliveryPayloadRow {
		return genDb.GetWebhookDeliveryPayloadRow{
			Type: typ, Severity: severity, OrgID: &org, WorkspaceID: &workspace, ResourceID: &resource,
			EnvironmentID: &environment, ResourceName: "nightly", EnvironmentName: "production", Data: []byte(data),
		}
	}
	jobFailed := inResource(events.JobRunFailed, "error", `{"region":"us-ca-1","runId":"`+run.String()+`"}`)
	jobFailed.Region, jobFailed.Reason, jobFailed.Message = region, "failed", "exit status 1"
	jobMissed := inResource(events.JobRunMissed, "warning", `{"region":"us-ca-1","count":3}`)
	jobMissed.Region, jobMissed.Reason = region, "agent_offline"
	degraded := inResource(events.ResourceDegraded, "warning", `{}`)
	degraded.Region, degraded.Reason = region, "crash_loop"
	deleted := inResource(events.ResourceDeleted, "normal", `{"name":"nightly"}`)
	deleted.ResourceName, deleted.EnvironmentID, deleted.EnvironmentName = "", nil, ""
	alert := func(typ, severity string) genDb.GetWebhookDeliveryPayloadRow {
		return genDb.GetWebhookDeliveryPayloadRow{
			Type: typ, Severity: severity, Message: "Disk on pg-0 is 91% full",
			Data: []byte(`{"labels":{"alertname":"PostgresDiskFull","severity":"critical"},"status":"firing"}`),
		}
	}
	tests := []struct {
		row      genDb.GetWebhookDeliveryPayloadRow
		headline string
		link     string
	}{
		{alert(events.AlertFiring, "error"), "\U0001F534 *Alert firing: PostgresDiskFull*", ""},
		{alert(events.AlertResolved, "normal"), "*Alert resolved: PostgresDiskFull*", ""},
		{jobFailed, "\U0001F534 *Job run failed: nightly in us-ca-1 (production)*", resourceLink},
		{jobMissed, "\u26A0\uFE0F *Job run missed: nightly in us-ca-1 (production)*", resourceLink},
		{inResource(events.BuildCreated, "normal", `{}`), "*Build queued: nightly (production)*", resourceLink},
		{deleted, "*Deleted: nightly*", workspaceLink},
		{degraded, "\u26A0\uFE0F *Degraded: nightly in us-ca-1 (production)*", resourceLink},
	}
	for _, tt := range tests {
		t.Run(tt.row.Type, func(t *testing.T) {
			body, err := webhooks.Render(webhooks.FormatSlack, tt.row, webURL)
			if err != nil {
				t.Fatal(err)
			}
			var message struct {
				Text string `json:"text"`
			}
			if err = json.Unmarshal(body, &message); err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(message.Text, "\n")
			if lines[0] != tt.headline {
				t.Errorf("headline = %q, want %q", lines[0], tt.headline)
			}
			wantLink := ""
			if tt.link != "" {
				wantLink = "<" + tt.link + "|Open in Loco>"
			}
			gotLink := lines[len(lines)-1]
			if !strings.HasPrefix(gotLink, "<") {
				gotLink = ""
			}
			if gotLink != wantLink {
				t.Errorf("link line = %q, want %q", gotLink, wantLink)
			}
		})
	}
}

func TestRenderKeepsDiscordEmbedsWithinTheirLimits(t *testing.T) {
	row := deployFailedRow()
	row.Reason = strings.Repeat("`é", 700)
	row.InitiatorName = strings.Repeat("ü", 1500)
	row.Message = strings.Repeat("m", 5000)
	row.ResourceName = strings.Repeat("r", 400)
	body, err := webhooks.Render(webhooks.FormatDiscord, row, webURL)
	if err != nil {
		t.Fatal(err)
	}
	var message struct {
		Embeds []struct {
			Title       string `json:"title"`
			Description string `json:"description"`
			Fields      []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"fields"`
			Footer struct {
				Text string `json:"text"`
			} `json:"footer"`
		} `json:"embeds"`
	}
	if err = json.Unmarshal(body, &message); err != nil {
		t.Fatal(err)
	}
	embed := message.Embeds[0]
	reason := embed.Fields[0].Value
	limits := []struct {
		name  string
		value string
		max   int
	}{
		{"title", embed.Title, 256}, {"description", embed.Description, 4096},
		{"reason", reason, 1024}, {"footer", embed.Footer.Text, 2048},
		{"embed", embed.Title + embed.Description + embed.Fields[0].Name + reason + embed.Footer.Text, 6000},
	}
	for _, l := range limits {
		if n := utf8.RuneCountInString(l.value); n > l.max || !utf8.ValidString(l.value) {
			t.Errorf("%s has %d characters, want valid UTF-8 within %d", l.name, n, l.max)
		}
	}
	if strings.Count(reason, "`") != 2 || !strings.HasPrefix(reason, "`") || !strings.HasSuffix(reason, "`") {
		t.Errorf("reason %q is not one closed code span", reason)
	}
}
