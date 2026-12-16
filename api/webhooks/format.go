package webhooks

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/internal/clip"
)

// Format is how a delivery's body is written: Loco's signed JSON, or a chat message its receiver posts as is.
type Format string

const (
	FormatGeneric Format = "generic"
	FormatSlack   Format = "slack"
	FormatDiscord Format = "discord"
)

var (
	slackHosts   = map[string]bool{"hooks.slack.com": true, "hooks.slack-gov.com": true}
	discordHosts = map[string]bool{
		"discord.com": true, "discordapp.com": true, "ptb.discord.com": true, "canary.discord.com": true,
	}
	// discordWebhookPath matches Discord's execute-webhook path; "/slack" selects its Slack-compatible endpoint.
	discordWebhookPath = regexp.MustCompile(`^/api(?:/v\d+)?/webhooks/\d+/[^/]+(/slack)?/?$`)
)

// FormatFor is the format the receiver at rawURL reads: Slack for a Slack incoming webhook or Discord's
// Slack-compatible endpoint, Discord for a Discord webhook, and generic for anything else.
func FormatFor(rawURL string) Format {
	u, err := url.Parse(rawURL)
	if err != nil {
		return FormatGeneric
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case slackHosts[host] && strings.HasPrefix(u.Path, "/services/"):
		return FormatSlack
	case discordHosts[host]:
		match := discordWebhookPath.FindStringSubmatch(u.Path)
		switch {
		case match == nil:
			return FormatGeneric
		case match[1] != "":
			return FormatSlack
		default:
			return FormatDiscord
		}
	default:
		return FormatGeneric
	}
}

// Names of the fields a chat message shows, filled from the delivery's record.
const (
	fieldTitle       = "event.title"
	fieldSeverity    = "event.severity"
	fieldRegion      = "event.region"
	fieldReason      = "event.reason"
	fieldMessage     = "event.message"
	fieldTime        = "event.time"
	fieldSubject     = "subject.name"
	fieldEnvironment = "environment.name"
	fieldActor       = "actor.name"
	fieldLink        = "link"
)

const (
	severityError   = "error"
	severityWarning = "warning"
	// Byte limits on each value keep a Discord embed within its character limits: 256 for the title, 1024 for a
	// field, 2048 for the footer and 6000 in all.
	maxTitle   = 256
	maxMessage = 2000
	maxShort   = 200
	linkLabel  = "Open in Loco"
	// alertName is the Alertmanager label that names an installation alert.
	alertName = "alertname"
)

var (
	// auditTitles names the audit actions a chat shows by label; others show their action name.
	auditTitles = map[string]string{"webhook.test": "Test event"}
	slackEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	// discordColors are embed colors by severity, as 0xRRGGBB.
	discordColors = map[string]int{severityError: 0xE5484D, severityWarning: 0xF5A524}
	discordNormal = 0x8B8D98
)

// fields are the named values of a delivery's record that a chat message shows; an absent value is empty.
type fields map[string]string

// Render writes a delivery of row in format; webURL is the dashboard links point to, or empty for none.
func Render(format Format, row genDb.GetWebhookDeliveryPayloadRow, webURL string) ([]byte, error) {
	if format != FormatSlack && format != FormatDiscord {
		return Body(row)
	}
	f, err := fieldsFrom(row, webURL)
	if err != nil {
		return nil, err
	}
	var message any = slackMessage(f)
	if format == FormatDiscord {
		message = discordMessage(f)
	}
	// Slack's and Discord's documented examples send <, > and & as is.
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(message); err != nil {
		return nil, fmt.Errorf("encode %s message: %w", format, err)
	}
	return bytes.TrimSuffix(body.Bytes(), []byte("\n")), nil
}

func fieldsFrom(row genDb.GetWebhookDeliveryPayloadRow, webURL string) (fields, error) {
	var data map[string]any
	if err := json.Unmarshal(row.Data, &data); err != nil {
		return nil, fmt.Errorf("decode record data: %w", err)
	}
	// The reason shows as code, which a backtick would end.
	reason := strings.ReplaceAll(cmp.Or(row.Reason, text(data, events.FieldReason)), "`", "'")
	message := cmp.Or(row.Message, text(data, events.FieldMessage), text(data, events.FieldDetail))
	subject := cmp.Or(
		row.ResourceName, text(data, events.FieldResourceName), text(data, events.FieldName), label(data, alertName),
	)
	actor := cmp.Or(row.SourceName, row.SourceEmail, row.InitiatorName, row.InitiatorEmail)
	return fields{
		fieldTitle:       title(row.Type),
		fieldSeverity:    row.Severity,
		fieldRegion:      row.Region,
		fieldReason:      clip.Bytes(reason, maxShort),
		fieldMessage:     clip.Bytes(message, maxMessage),
		fieldTime:        row.RecordedAt.UTC().Format(time.RFC3339),
		fieldSubject:     clip.Bytes(subject, maxShort),
		fieldEnvironment: row.EnvironmentName,
		fieldActor:       clip.Bytes(actor, maxShort),
		fieldLink:        link(row, dashboard(webURL)),
	}, nil
}

// headline is the message's first line, such as "Deploy failed: web in us-ca-1 (production)".
func (f fields) headline() string {
	var b strings.Builder
	b.WriteString(f[fieldTitle])
	if f[fieldSubject] != "" {
		b.WriteString(": " + f[fieldSubject])
	}
	if f[fieldRegion] != "" {
		b.WriteString(" in " + f[fieldRegion])
	}
	if f[fieldEnvironment] != "" {
		b.WriteString(" (" + f[fieldEnvironment] + ")")
	}
	return clip.Bytes(b.String(), maxTitle)
}

type slackBody struct {
	Text string `json:"text"`
}

func slackMessage(f fields) slackBody {
	var b strings.Builder
	switch f[fieldSeverity] {
	// Unicode emoji, since Discord's Slack-compatible endpoint shows Slack's :name: codes as text.
	case severityError:
		b.WriteString("🔴 ")
	case severityWarning:
		b.WriteString("⚠️ ")
	}
	b.WriteString("*" + slackEscape.Replace(f.headline()) + "*")
	if f[fieldMessage] != "" {
		b.WriteString("\n" + slackEscape.Replace(f[fieldMessage]))
	}
	if f[fieldReason] != "" {
		b.WriteString("\nReason: `" + slackEscape.Replace(f[fieldReason]) + "`")
	}
	if f[fieldActor] != "" {
		b.WriteString("\nBy " + slackEscape.Replace(f[fieldActor]))
	}
	if f[fieldLink] != "" {
		b.WriteString("\n<" + f[fieldLink] + "|" + linkLabel + ">")
	}
	return slackBody{Text: b.String()}
}

type discordBody struct {
	Embeds []discordEmbed `json:"embeds"`
}

type discordEmbed struct {
	Title       string         `json:"title"`
	Description string         `json:"description,omitempty"`
	URL         string         `json:"url,omitempty"`
	Color       int            `json:"color"`
	Timestamp   string         `json:"timestamp"`
	Fields      []discordField `json:"fields,omitempty"`
	Footer      *discordFooter `json:"footer,omitempty"`
}

type discordField struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Inline bool   `json:"inline"`
}

type discordFooter struct {
	Text string `json:"text"`
}

func discordMessage(f fields) discordBody {
	embed := discordEmbed{
		Title:       f.headline(),
		Description: f[fieldMessage],
		URL:         f[fieldLink],
		Color:       discordNormal,
		Timestamp:   f[fieldTime],
	}
	if color, ok := discordColors[f[fieldSeverity]]; ok {
		embed.Color = color
	}
	if f[fieldReason] != "" {
		embed.Fields = []discordField{{Name: "Reason", Value: "`" + f[fieldReason] + "`", Inline: true}}
	}
	if f[fieldActor] != "" {
		embed.Footer = &discordFooter{Text: "By " + f[fieldActor]}
	}
	return discordBody{Embeds: []discordEmbed{embed}}
}

// title is the dashboard's label for an event type, a label for a few audit actions, or the type itself.
func title(typ string) string {
	if t, ok := auditTitles[typ]; ok {
		return t
	}
	return events.Title(typ, "")
}

// dashboard is webURL without its trailing slash, or empty unless it is an absolute HTTP(S) URL.
func dashboard(webURL string) string {
	u, err := url.Parse(webURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return strings.TrimSuffix(webURL, "/")
}

// link is the dashboard page of the record's resource, cluster or workspace, or empty without a dashboard. A deleted
// resource links to its workspace.
func link(row genDb.GetWebhookDeliveryPayloadRow, base string) string {
	switch {
	case base == "":
		return ""
	case row.SubjectType != nil && *row.SubjectType == events.SubjectCluster && row.SubjectID != nil:
		return base + "/system/clusters/" + row.SubjectID.String()
	case row.OrgID == nil || row.WorkspaceID == nil || row.Type == audit.WorkspaceDeleted:
		return ""
	}
	workspace := base + "/org/" + row.OrgID.String() + "/wks/" + row.WorkspaceID.String()
	if row.ResourceID == nil || strings.HasSuffix(row.Type, ".deleted") {
		return workspace
	}
	page := workspace + "/resource/" + row.ResourceID.String()
	if row.EnvironmentID != nil {
		page += "?env=" + row.EnvironmentID.String()
	}
	return page
}

// label is the value of an alert's label, or empty.
func label(data map[string]any, key string) string {
	if labels, ok := data["labels"].(map[string]any); ok {
		return text(labels, key)
	}
	return ""
}

// text is data's string value at key, or empty.
func text(data map[string]any, key string) string {
	if s, ok := data[key].(string); ok {
		return s
	}
	return ""
}
