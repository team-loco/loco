package service

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/webhooksig"
	"github.com/team-loco/loco/api/sweepers"
	"github.com/team-loco/loco/api/webhooks"
	"github.com/team-loco/loco/api/webhooks/webhookstest"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	configv1 "github.com/team-loco/loco/gen/go/loco/config/v1"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	userv1 "github.com/team-loco/loco/gen/go/loco/user/v1"
	loco "github.com/team-loco/loco/k8sapi/v1alpha1"
)

// Consumers of install webhooks test their handlers against the files in payloadDir. Each record also has the
// Slack and Discord messages it renders as, in files named after the format.
var updatePayloads = flag.Bool("update-payloads", false, "rewrite testdata/webhook-payloads from the API's output")

const (
	payloadDir    = "testdata/webhook-payloads"
	payloadTime   = "2026-01-02T03:04:05Z"
	payloadWebURL = "https://loco.example.com"
)

var (
	payloadUUID      = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	chatFormats      = []webhooks.Format{webhooks.FormatSlack, webhooks.FormatDiscord}
	payloadTimestamp = regexp.MustCompile(`"\d{4}-\d{2}-\d{2}T[0-9:.]+(?:Z|[+-]\d{2}:\d{2})"`)
	// payloadVolatile are the numbers that differ between runs, with the value each file holds instead.
	payloadVolatile = map[string]int{"seq": 1, events.FieldSilentSeconds: 600}
)

// payloadCase records events through the code that records them in production. Each of its types has a payload
// file named after the type and the case's suffix.
type payloadCase struct {
	record func(t *testing.T) *pgxpool.Pool
	suffix string
	types  []string
}

var payloadCases = map[string]payloadCase{
	"build failed": {record: payloadBuildFailed, types: []string{events.BuildFailed}},
	"build upload expired": {
		record: payloadBuildUploadExpired,
		suffix: "." + events.BuildFailureUploadExpired,
		types:  []string{events.BuildFailed},
	},
	"deployment failed": {record: payloadDeploymentFailed, types: []string{events.DeploymentFailed}},
	"deployment by token failed": {
		record: payloadTokenDeploymentFailed, suffix: ".api_token", types: []string{events.DeploymentFailed},
	},
	"deployment stopped for restarts": {
		record: payloadDeploymentRestartsExhausted,
		suffix: "." + string(loco.ProblemRestartsExhausted),
		types:  []string{events.DeploymentFailed},
	},
	"cluster heartbeats": {record: payloadClusterEvents, types: []string{
		events.ClusterSilent, events.ClusterRecovered, events.ClusterHealthChanged,
	}},
	"invitation": {record: payloadInvitations, types: []string{
		audit.InvitationCreated, audit.InvitationResent, audit.InvitationRevoked,
	}},
	"user deleted":  {record: payloadUserDeleted, types: []string{audit.UserDeleted}},
	"org suspended": {record: payloadOrgSuspended, types: []string{audit.OrgSuspended}},
}

// TestWebhookPayloadsMatchTheirFiles renders each case's deliveries with the webhook writer and compares them with
// their files, so a change to what an install webhook receives changes a file its consumers test against.
func TestWebhookPayloadsMatchTheirFiles(t *testing.T) {
	t.Parallel()
	known := map[string]bool{}
	for name, c := range payloadCases {
		for _, eventType := range c.types {
			known[eventType+c.suffix+".json"] = true
			for _, format := range chatFormats {
				known[eventType+c.suffix+"."+string(format)+".json"] = true
			}
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := c.record(t)
			for _, eventType := range c.types {
				assertPayloadFile(t, pool, eventType+c.suffix, eventType)
			}
		})
	}
	files, err := os.ReadDir(payloadDir)
	if err != nil && !*updatePayloads {
		t.Fatal(err)
	}
	for _, file := range files {
		if !known[file.Name()] {
			t.Errorf("%s/%s has no case that records it", payloadDir, file.Name())
		}
	}
}

// seedInstallReceiver adds an install webhook that receives every event.
func seedInstallReceiver(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	hooks := []webhookstest.Webhook{{URL: installURL, Secret: webhooksig.NewSecret(), EventTypes: []string{}}}
	if err := webhookstest.SeedInstallWebhooks(t.Context(), pool, newTestKeyProvider(t, "k1"), hooks); err != nil {
		t.Fatal(err)
	}
}

func payloadBuildFailed(t *testing.T) *pgxpool.Pool {
	t.Helper()
	f := newBuildFixture(t)
	seedInstallReceiver(t, f.pool)
	session, _ := f.dispatchSession()
	failed := buildStatus(f.queued(t), agentv1.BuildPhase_BUILD_PHASE_FAILED)
	failed.Message = "exit status 2"
	if err := session.handleBuildStatus(f.ctx, failed); err != nil {
		t.Fatal(err)
	}
	return f.pool
}

func payloadBuildUploadExpired(t *testing.T) *pgxpool.Pool {
	t.Helper()
	f := newBuildFixture(t)
	seedInstallReceiver(t, f.pool)
	id := f.create(t, 10).GetBuildId()
	const age = `UPDATE builds SET id = uuidv7(interval '-1 day'), created_at = now() - interval '1 day'
		WHERE id = $1`
	if _, err := f.pool.Exec(t.Context(), age, id); err != nil {
		t.Fatal(err)
	}
	config := sweepers.SourceSweepConfig{
		UploadGrace: time.Hour, OrphanMinAge: 24 * time.Hour, BuildBatch: 10, OrphanPageSize: 10, OrphanMaxPages: 1,
	}
	sweeper := sweepers.NewSourceSweeper(f.pool, f.queries, f.bucket, config, FinishBuildDeployments)
	if result, err := sweeper.Sweep(t.Context()); err != nil || result.Expired != 1 {
		t.Fatalf("sweep expired %d builds, error %v, want 1", result.Expired, err)
	}
	return f.pool
}

func payloadDeploymentFailed(t *testing.T) *pgxpool.Pool {
	t.Helper()
	f := newDeployFixture(t)
	f.nameUser(t)
	return failDeployment(t, f, genDb.DeploymentActorTypeUser, f.userID)
}

// payloadTokenDeploymentFailed is a deployment an API token requested, so its initiator has no email.
func payloadTokenDeploymentFailed(t *testing.T) *pgxpool.Pool {
	t.Helper()
	f := newDeployFixture(t)
	return failDeployment(t, f, genDb.DeploymentActorTypeApiToken, f.apiToken(t))
}

func failDeployment(
	t *testing.T,
	f *deployFixture,
	actorType genDb.DeploymentActorType,
	actorID uuid.UUID,
) *pgxpool.Pool {
	t.Helper()
	seedInstallReceiver(t, f.pool)
	f.deployAs(t, actorType, actorID)
	f.reportStatus(t, &agentv1.PlacementStatus{
		Problem: &agentv1.ProblemReport{Reason: string(loco.ProblemDeployTimeout), Detail: failedDeployMessage},
		Stopped: deployTimedOut(),
	})
	return f.pool
}

// payloadDeploymentRestartsExhausted is a first version the controller stopped because a replica restarted too often.
func payloadDeploymentRestartsExhausted(t *testing.T) *pgxpool.Pool {
	t.Helper()
	f := newDeployFixture(t)
	seedInstallReceiver(t, f.pool)
	f.nameUser(t)
	f.deployAs(t, genDb.DeploymentActorTypeUser, f.userID)
	for range 3 {
		f.reportStatus(t, stoppedReport())
	}
	return f.pool
}

func payloadClusterEvents(t *testing.T) *pgxpool.Pool {
	t.Helper()
	f := newDeployFixture(t)
	seedInstallReceiver(t, f.pool)
	server := f.agentServer()
	server.recordCurrentHeartbeat(t.Context(), f.clusterID, healthyHeartbeat())
	f.setLastHeartbeat(t, 10*time.Minute)
	sweeper := sweepers.NewClusterSilenceSweeper(f.pool, ClusterSilentAfter(testHeartbeatInterval))
	if silenced, err := sweeper.Sweep(t.Context()); err != nil || silenced != 1 {
		t.Fatalf("sweep silenced %d clusters, error %v, want 1", silenced, err)
	}
	server.recordCurrentHeartbeat(t.Context(), f.clusterID, healthyHeartbeat())
	server.recordCurrentHeartbeat(t.Context(), f.clusterID, degradedHeartbeat())
	return f.pool
}

func payloadInvitations(t *testing.T) *pgxpool.Pool {
	t.Helper()
	f := newDeployFixture(t)
	seedInstallReceiver(t, f.pool)
	f.nameUser(t)
	owner := f.tenant.owner(t)
	config := InvitationConfig{TTL: invitationTestTTL, WebURL: invitationWebURL}
	orgs := NewOrgServer(f.pool, f.queries, config, limits.Defaults(), nil)
	invited, err := orgs.InviteOrgMember(owner, &orgv1.InviteOrgMemberRequest{
		OrgId: f.organizationID(t), Email: invitationEmail,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := invited.GetInvitation().GetId()
	if _, err = orgs.ResendInvitation(owner, &orgv1.ResendInvitationRequest{Id: id}); err != nil {
		t.Fatal(err)
	}
	if _, err = orgs.RevokeInvitation(owner, &orgv1.RevokeInvitationRequest{Id: id}); err != nil {
		t.Fatal(err)
	}
	return f.pool
}

func payloadUserDeleted(t *testing.T) *pgxpool.Pool {
	t.Helper()
	f := newDeployFixture(t)
	seedInstallReceiver(t, f.pool)
	userID := signUp(t, openResolver(t, f.pool), "leaving-subject", "leaving@example.com")
	request := &userv1.DeleteUserRequest{UserId: userID.String()}
	if _, err := NewUserServer(
		f.pool,
		f.queries,
		nil,
		configv1.DeploymentMode_DEPLOYMENT_MODE_SELF_HOSTED,
	).DeleteUser(scoped(t, f.queries, userID), request); err != nil {
		t.Fatal(err)
	}
	return f.pool
}

func payloadOrgSuspended(t *testing.T) *pgxpool.Pool {
	t.Helper()
	f := newDeployFixture(t)
	seedInstallReceiver(t, f.pool)
	f.mustSuspend(t)
	return f.pool
}

// assertPayloadFile renders the install webhook's one delivery of eventType and compares it with the file.
func assertPayloadFile(t *testing.T, pool *pgxpool.Pool, file, eventType string) {
	t.Helper()
	var ids []uuid.UUID
	if err := pool.QueryRow(t.Context(), `
SELECT coalesce(array_agg(d.id), '{}') FROM webhook_deliveries d
JOIN webhooks w ON w.id = d.webhook_id AND w.kind = 'install'
LEFT JOIN events e ON e.seq = d.event_seq
LEFT JOIN audit_log a ON a.seq = d.audit_seq
WHERE coalesce(e.type, a.action) = $1`, eventType).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 {
		t.Fatalf("%s: %d install deliveries of %s, want 1", file, len(ids), eventType)
	}
	row, err := genDb.New(pool).GetWebhookDeliveryPayload(t.Context(), ids[0])
	if err != nil {
		t.Fatal(err)
	}
	body, err := webhooks.Body(row)
	if err != nil {
		t.Fatal(err)
	}
	assertMatchesFile(t, file+".json", body)
	for _, format := range chatFormats {
		if body, err = webhooks.Render(format, row, payloadWebURL); err != nil {
			t.Fatal(err)
		}
		assertMatchesFile(t, file+"."+string(format)+".json", body)
	}
}

// assertMatchesFile compares a normalized delivery body with the file named name in payloadDir.
func assertMatchesFile(t *testing.T, name string, body []byte) {
	t.Helper()
	got := normalizePayload(t, body)
	path := filepath.Join(payloadDir, name)
	if *updatePayloads {
		if err := os.MkdirAll(payloadDir, 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s differs from the delivery. Run go test ./service -run TestWebhookPayloadsMatchTheirFiles "+
			"-update-payloads and update every consumer of the file.\ngot:\n%s", path, got)
	}
}

// normalizePayload replaces what differs between runs: each distinct UUID by a numbered one, every timestamp by
// payloadTime and the numbers in payloadVolatile by their fixed values. Keys come out sorted.
func normalizePayload(t *testing.T, body []byte) []byte {
	t.Helper()
	var payload any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	// Encoding sorts the keys, so numbering the UUIDs in that order keeps the numbers stable. Chat messages keep
	// their <, > and & as sent.
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(payload); err != nil {
		t.Fatal(err)
	}
	sorted := encoded.Bytes()
	ids := map[string]string{}
	sorted = payloadUUID.ReplaceAllFunc(sorted, func(match []byte) []byte {
		if _, seen := ids[string(match)]; !seen {
			ids[string(match)] = fmt.Sprintf("00000000-0000-4000-8000-%012d", len(ids)+1)
		}
		return []byte(ids[string(match)])
	})
	sorted = payloadTimestamp.ReplaceAll(sorted, []byte(`"`+payloadTime+`"`))
	for field, fixed := range payloadVolatile {
		sorted = regexp.MustCompile(`"`+field+`":\d+`).ReplaceAll(sorted, fmt.Appendf(nil, `"%s":%d`, field, fixed))
	}
	var out bytes.Buffer
	if err := json.Indent(&out, bytes.TrimSpace(sorted), "", "  "); err != nil {
		t.Fatal(err)
	}
	return append(out.Bytes(), '\n')
}
