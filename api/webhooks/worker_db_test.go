package webhooks_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertest"
	"github.com/riverqueue/river/rivertype"
	standardwebhooks "github.com/standard-webhooks/standard-webhooks/libraries/go"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/authz"
	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/secretkeys"
	"github.com/team-loco/loco/api/pkg/transit"
	"github.com/team-loco/loco/api/pkg/transit/transittest"
	"github.com/team-loco/loco/api/reqctx"
	"github.com/team-loco/loco/api/service"
	"github.com/team-loco/loco/api/webhooks"
	webhookv1 "github.com/team-loco/loco/gen/go/loco/webhook/v1"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
)

const (
	orgName        = "acme"
	transitTimeout = 2 * time.Second
	dekCacheTTL    = time.Minute
)

type receiver struct {
	srv          *httptest.Server
	status       atomic.Int32
	mu           sync.Mutex
	payloads     []webhooks.Payload
	traceparents []string
	paths        []string
	ids          []string
}

func newReceiver(t *testing.T, secret string) *receiver {
	t.Helper()
	verifier, err := standardwebhooks.NewWebhook(secret)
	if err != nil {
		t.Fatalf("verifier: %v", err)
	}
	r := &receiver{}
	r.status.Store(http.StatusNoContent)
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, readErr := io.ReadAll(req.Body)
		if readErr != nil {
			t.Errorf("read body: %v", readErr)
		}
		if verifyErr := verifier.Verify(body, req.Header); verifyErr != nil {
			t.Errorf("signature: %v", verifyErr)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var p webhooks.Payload
		if err := json.Unmarshal(body, &p); err != nil {
			t.Errorf("payload: %v", err)
		}
		r.mu.Lock()
		r.payloads = append(r.payloads, p)
		r.paths = append(r.paths, req.URL.Path)
		r.ids = append(r.ids, req.Header.Get(standardwebhooks.HeaderWebhookID))
		r.traceparents = append(r.traceparents, req.Header.Get("Traceparent"))
		r.mu.Unlock()
		w.WriteHeader(int(r.status.Load()))
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *receiver) types() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.payloads))
	for i, p := range r.payloads {
		out[i] = p.Type
	}
	return out
}

type fixture struct {
	pool        *pgxpool.Pool
	queries     *genDb.Queries
	provider    secretkeys.Provider
	userID      uuid.UUID
	orgID       uuid.UUID
	workspaceID uuid.UUID
	other       uuid.UUID
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	pool := dbtest.NewPool(t)
	q := genDb.New(pool)
	user, err := q.CreateUser(t.Context(), genDb.CreateUserParams{Email: "owner@acme.test"})
	if err != nil {
		t.Fatalf("user: %v", err)
	}
	org, err := q.CreateOrganization(
		t.Context(),
		genDb.CreateOrganizationParams{Name: orgName, CreatedBy: new(user.ID)},
	)
	if err != nil {
		t.Fatalf("org: %v", err)
	}
	workspace, err := q.CreateWorkspace(t.Context(), genDb.CreateWorkspaceParams{
		OrgID: org.ID, Name: "storefront", CreatedBy: user.ID,
	})
	if err != nil {
		t.Fatalf("workspace: %v", err)
	}
	other, err := q.CreateWorkspace(t.Context(), genDb.CreateWorkspaceParams{
		OrgID: org.ID, Name: "billing", CreatedBy: user.ID,
	})
	if err != nil {
		t.Fatalf("other workspace: %v", err)
	}
	return &fixture{
		pool:        pool,
		queries:     q,
		provider:    newKeyProvider(t, transittest.New(t)),
		userID:      user.ID,
		orgID:       org.ID,
		workspaceID: workspace,
		other:       other,
	}
}

// newKeyProvider returns the provider the API runs with, against a fake Transit server.
func newKeyProvider(t *testing.T, fake *transittest.Fake) *secretkeys.DEKCache {
	t.Helper()
	server := fake.Server()
	client, err := transit.New(t.Context(), transit.Config{
		Address:        server.URL,
		Mount:          transittest.Mount,
		Auth:           transit.AuthToken,
		Token:          transittest.Token,
		Timeout:        transitTimeout,
		StartupTimeout: transitTimeout,
		RenewMargin:    time.Second,
		RenewRetry:     time.Second,
	})
	if err != nil {
		t.Fatalf("transit client: %v", err)
	}
	provider, err := secretkeys.New(t.Context(), client, secretkeys.Config{Key: transittest.Key, CacheTTL: dekCacheTTL})
	if err != nil {
		t.Fatalf("key provider: %v", err)
	}
	return provider
}

func (f *fixture) worker(provider secretkeys.Provider, workspacePrivate bool) *webhooks.Worker {
	workspace := webhooks.NewClient(testConfig, workspacePrivate)
	return webhooks.NewWorker(f.queries, provider, testConfig, workspace, webhooks.NewClient(testConfig, true))
}

// deliverDue works each unfinished delivery job once, as if its retry delay had passed, and returns how many.
func (f *fixture) deliverDue(ctx context.Context, t *testing.T, worker *webhooks.Worker) int {
	t.Helper()
	var ids []int64
	if err := f.pool.QueryRow(t.Context(), `
SELECT coalesce(array_agg(id ORDER BY id), '{}') FROM river_job
WHERE kind = 'webhook_delivery' AND state IN ('available', 'retryable', 'scheduled')`).Scan(&ids); err != nil {
		t.Fatalf("due jobs: %v", err)
	}
	driver := riverpgxv5.New(nil)
	client, err := river.NewClient(driver, &river.Config{})
	if err != nil {
		t.Fatal(err)
	}
	runner := rivertest.NewWorker(t, driver, &river.Config{}, worker)
	for _, id := range ids {
		tx, beginErr := f.pool.Begin(t.Context())
		if beginErr != nil {
			t.Fatal(beginErr)
		}
		job, getErr := client.JobGetTx(t.Context(), tx, id)
		if getErr != nil {
			t.Fatal(getErr)
		}
		var panicked *rivertest.PanicError
		if _, workErr := runner.WorkJob(ctx, t, tx, job); errors.As(workErr, &panicked) {
			t.Fatal(workErr)
		}
		if commitErr := tx.Commit(t.Context()); commitErr != nil {
			t.Fatal(commitErr)
		}
	}
	return len(ids)
}

// jobState is the state of the River job that sends the webhook's only delivery.
func (f *fixture) jobState(t *testing.T, webhookID uuid.UUID) (rivertype.JobState, time.Time) {
	t.Helper()
	var state rivertype.JobState
	var scheduled time.Time
	if err := f.pool.QueryRow(t.Context(), `
SELECT j.state, j.scheduled_at FROM river_job j
JOIN webhook_deliveries d ON d.id = (j.args->>'delivery_id')::uuid
WHERE d.webhook_id = $1`, webhookID).Scan(&state, &scheduled); err != nil {
		t.Fatalf("delivery job: %v", err)
	}
	return state, scheduled
}

// stored returns webhook id's data key and sealed secrets as the database holds them.
func (f *fixture) stored(t *testing.T, id uuid.UUID) (secretkeys.WrappedKey, []byte, []byte) {
	t.Helper()
	var key secretkeys.WrappedKey
	var secret, previous []byte
	if err := f.pool.QueryRow(
		t.Context(),
		"SELECT provider, kek_id, wrapped_dek, secret, previous_secret FROM webhooks WHERE id = $1",
		id,
	).Scan(&key.Provider, &key.KeyID, &key.Bytes, &secret, &previous); err != nil {
		t.Fatalf("stored secrets: %v", err)
	}
	return key, secret, previous
}

// assertSealed fails when a stored column holds secret or the key bytes it encodes.
func assertSealed(t *testing.T, stored []byte, secret string) {
	t.Helper()
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, "whsec_"))
	if err != nil {
		t.Fatalf("decode secret: %v", err)
	}
	if len(stored) == 0 || bytes.Contains(stored, []byte(secret)) || bytes.Contains(stored, key) {
		t.Fatalf("stored secret column %x holds the plain secret %q", stored, secret)
	}
}

func (f *fixture) webhook(t *testing.T, workspace uuid.UUID, types ...string) (genDb.Webhook, string) {
	t.Helper()
	secret := newSecret(t)
	if types == nil {
		types = []string{}
	}
	id := uuid.Must(uuid.NewV7())
	key, sealed, err := webhooks.SealSecretWithNewKey(t.Context(), f.provider, id, secret)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	w, err := f.queries.CreateWorkspaceWebhook(t.Context(), genDb.CreateWorkspaceWebhookParams{
		ID:          id,
		WorkspaceID: workspace,
		Url:         "https://placeholder.test",
		Provider:    key.Provider,
		KekID:       key.KeyID,
		WrappedDek:  key.Bytes,
		Secret:      sealed,
		EventTypes:  types,
	})
	if err != nil {
		t.Fatalf("webhook: %v", err)
	}
	return w, secret
}

func (f *fixture) record(t *testing.T, workspace uuid.UUID, eventType string) {
	t.Helper()
	if err := events.Observe(context.Background(), f.queries, events.Observation{
		Type:        eventType,
		WorkspaceID: &workspace,
		Data:        map[string]any{events.FieldName: orgName},
	}); err != nil {
		t.Fatalf("record: %v", err)
	}
}

func (f *fixture) setURL(t *testing.T, id uuid.UUID, url string) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), "UPDATE webhooks SET url = $1 WHERE id = $2", url, id); err != nil {
		t.Fatalf("set url: %v", err)
	}
}

func (f *fixture) deliveries(t *testing.T, webhookID uuid.UUID) []genDb.ListWebhookDeliveriesRow {
	t.Helper()
	rows, err := f.queries.ListWebhookDeliveries(t.Context(), genDb.ListWebhookDeliveriesParams{
		WebhookID: webhookID, MaxRows: 100,
	})
	if err != nil {
		t.Fatalf("deliveries: %v", err)
	}
	return rows
}

// owner supplies the authenticated principal that the API interceptor would attach.
func (f *fixture) owner(t *testing.T) context.Context {
	t.Helper()
	return reqctx.WithPrincipal(t.Context(), reqctx.Principal{
		Entity: genDb.Entity{Type: genDb.EntityTypeUser, ID: f.userID},
		UserID: f.userID, ActorType: genDb.DeploymentActorTypeUser, ActorID: f.userID,
		Scopes: authz.OrgRoleScopes(f.orgID, genDb.OrgRoleAdmin),
	})
}

func TestWorkspaceWebhookSendsUpdatesRedeliveriesAndTestEvents(t *testing.T) {
	f := newFixture(t)
	ctx := f.owner(t)
	api := service.NewWebhookServer(f.pool, f.queries, f.provider, true, limits.Defaults())
	// The API generates the secret, so the receiver is installed after creation.
	created, err := api.CreateWebhook(ctx, &webhookv1.CreateWebhookRequest{
		WorkspaceId: f.workspaceID.String(), Url: "https://placeholder.test",
		EventTypes: []string{audit.WorkspaceUpdated},
	})
	if err != nil {
		t.Fatal(err)
	}
	hookID := created.GetWebhook().GetId()
	receiver := newReceiver(t, created.GetSecret())
	update := func(path string) {
		t.Helper()
		updated, updateErr := api.UpdateWebhook(ctx, &webhookv1.UpdateWebhookRequest{
			WorkspaceId: f.workspaceID.String(), WebhookId: hookID,
			Url: receiver.srv.URL + path, EventTypes: []string{audit.WorkspaceUpdated},
		})
		if updateErr != nil || updated.GetWebhook().GetUrl() != receiver.srv.URL+path {
			t.Fatalf("update endpoint = %v (%v)", updated, updateErr)
		}
	}
	workspace := service.NewWorkspaceServer(f.pool, f.queries, limits.Defaults(), nil)
	worker := f.worker(f.provider, true)
	touch := func(description string) {
		t.Helper()
		if _, updateErr := workspace.UpdateWorkspace(ctx, &workspacev1.UpdateWorkspaceRequest{
			WorkspaceId: f.workspaceID.String(), Description: new(description),
		}); updateErr != nil {
			t.Fatal(updateErr)
		}
		if sent := f.deliverDue(t.Context(), t, worker); sent != 1 {
			t.Fatalf("sent %d deliveries, want one workspace update", sent)
		}
	}
	const (
		initialPath = "/first"
		movedPath   = "/second"
	)
	update(initialPath)
	touch("first")
	update(movedPath)
	touch("second")

	first := f.deliveries(t, uuid.MustParse(hookID))[1]
	if _, err = api.RedeliverWebhookDelivery(ctx, &webhookv1.RedeliverWebhookDeliveryRequest{
		WorkspaceId: f.workspaceID.String(), WebhookId: hookID, DeliveryId: first.ID.String(),
	}); err != nil {
		t.Fatal(err)
	}
	if sent := f.deliverDue(t.Context(), t, worker); sent != 1 {
		t.Fatalf("sent %d redeliveries, want one", sent)
	}
	if _, err = api.SendTestEvent(ctx, &webhookv1.SendTestEventRequest{
		WorkspaceId: f.workspaceID.String(), WebhookId: hookID,
	}); err != nil {
		t.Fatal(err)
	}
	if sent := f.deliverDue(t.Context(), t, worker); sent != 1 {
		t.Fatalf("sent %d test events, want one", sent)
	}

	receiver.mu.Lock()
	defer receiver.mu.Unlock()
	if !slices.Equal(receiver.paths, []string{initialPath, movedPath, movedPath, movedPath}) {
		t.Fatalf("delivery paths = %v", receiver.paths)
	}
	initial, repeated, ping := receiver.payloads[0], receiver.payloads[2], receiver.payloads[3]
	if initial.Type != audit.WorkspaceUpdated || !reflect.DeepEqual(initial, repeated) {
		t.Fatalf("redelivery changed the workspace update: initial=%+v repeated=%+v", initial, repeated)
	}
	if receiver.ids[0] != first.ID.String() || receiver.ids[2] != receiver.ids[0] {
		t.Fatalf("redelivery IDs = %v, want %s reused", receiver.ids, first.ID)
	}
	if ping.Type != audit.WebhookTest || ping.Subject.Type != events.SubjectWebhook ||
		!sameID(ping.Subject.ID, uuid.MustParse(hookID)) {
		t.Fatalf("test event = %+v", ping)
	}
}

func TestTokenRequestActorReachesAuditAndWebhook(t *testing.T) {
	t.Parallel()
	for _, scope := range []genDb.EntityType{
		genDb.EntityTypeOrganization, genDb.EntityTypeWorkspace, genDb.EntityTypeResource,
	} {
		t.Run(string(scope), func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			hook, secret := f.webhook(t, f.workspaceID)
			receiver := newReceiver(t, secret)
			f.setURL(t, hook.ID, receiver.srv.URL)
			tokenID := uuid.New()
			ctx := reqctx.WithPrincipal(t.Context(), reqctx.Principal{
				Entity:    genDb.Entity{Type: scope, ID: uuid.New()},
				ActorType: genDb.DeploymentActorTypeApiToken,
				ActorID:   tokenID,
				UserID:    uuid.New(),
			})
			if err := audit.Record(ctx, f.queries, audit.Action{
				Name: audit.ResourceUpdated, WorkspaceID: &f.workspaceID,
			}); err != nil {
				t.Fatalf("record: %v", err)
			}
			rows, err := audit.List(t.Context(), genDb.New(f.pool), audit.Query{
				OrgID: f.orgID, ActorID: &tokenID, Limit: 10,
			})
			if err != nil || len(rows) != 1 {
				t.Fatalf("token audit records = %d (%v), want one", len(rows), err)
			}
			record := rows[0]
			if record.PrincipalType != genDb.PrincipalTypeApiToken || !sameID(record.PrincipalID, tokenID) {
				t.Fatalf(
					"audit principal = %s/%v, want api_token/%s",
					record.PrincipalType,
					record.PrincipalID,
					tokenID,
				)
			}
			if sent := f.deliverDue(t.Context(), t, f.worker(f.provider, true)); sent != 1 {
				t.Fatalf("sent %d deliveries, want one", sent)
			}
			receiver.mu.Lock()
			defer receiver.mu.Unlock()
			if len(receiver.payloads) != 1 {
				t.Fatalf("payloads = %d, want one", len(receiver.payloads))
			}
			actor := receiver.payloads[0].Actor
			if actor == nil {
				t.Fatal("webhook payload has no actor")
			}
			if actor.Type != string(record.PrincipalType) || !sameID(actor.ID, tokenID) {
				t.Fatalf("webhook actor = %+v, want api_token/%s", actor, tokenID)
			}
		})
	}
}

func TestEventsFanOutToMatchingWebhooks(t *testing.T) {
	f := newFixture(t)
	all, allSecret := f.webhook(t, f.workspaceID)
	filtered, filteredSecret := f.webhook(t, f.workspaceID, events.BuildCreated)
	foreign, foreignSecret := f.webhook(t, f.other)
	everything := newReceiver(t, allSecret)
	onlyEnvironments := newReceiver(t, filteredSecret)
	otherWorkspace := newReceiver(t, foreignSecret)
	f.setURL(t, all.ID, everything.srv.URL)
	f.setURL(t, filtered.ID, onlyEnvironments.srv.URL)
	f.setURL(t, foreign.ID, otherWorkspace.srv.URL)

	f.record(t, f.workspaceID, events.BuildCreated)
	f.record(t, f.workspaceID, events.BuildSucceeded)
	f.record(t, f.other, events.BuildSucceeded)
	if err := events.Observe(
		t.Context(),
		f.queries,
		events.Observation{Type: events.BuildStarted, OrgID: &f.orgID},
	); err != nil {
		t.Fatalf("org event: %v", err)
	}
	if err := events.Observe(
		t.Context(),
		f.queries,
		events.Observation{Type: events.ClusterRecovered},
	); err != nil {
		t.Fatalf("org-less event: %v", err)
	}

	if got := len(f.deliveries(t, all.ID)); got != 2 {
		t.Fatalf("all-events webhook deliveries = %d, want 2", got)
	}
	if got := len(f.deliveries(t, filtered.ID)); got != 1 {
		t.Fatalf("filtered webhook deliveries = %d, want 1", got)
	}
	if got := len(f.deliveries(t, foreign.ID)); got != 1 {
		t.Fatalf("other workspace's webhook deliveries = %d, want 1", got)
	}

	worker := f.worker(f.provider, true)
	if sent := f.deliverDue(t.Context(), t, worker); sent != 4 {
		t.Fatalf("sent %d deliveries, want 4", sent)
	}
	if got := onlyEnvironments.types(); len(got) != 1 || got[0] != events.BuildCreated {
		t.Fatalf("filtered receiver got %v", got)
	}
	if got := everything.types(); len(got) != 2 {
		t.Fatalf("all-events receiver got %v", got)
	}
	if got := otherWorkspace.types(); len(got) != 1 || got[0] != events.BuildSucceeded {
		t.Fatalf("other workspace's receiver got %v", got)
	}
	everything.mu.Lock()
	p := everything.payloads[0]
	everything.mu.Unlock()
	var data map[string]string
	if err := json.Unmarshal(p.Data, &data); err != nil || data[events.FieldName] != orgName {
		t.Fatalf("payload data = %s (%v)", p.Data, err)
	}
	if !sameID(p.WorkspaceID, f.workspaceID) || !sameID(p.OrgID, f.orgID) {
		t.Fatalf("payload scope = %v/%v, want %s/%s", p.OrgID, p.WorkspaceID, f.orgID, f.workspaceID)
	}
	if p.Producer == nil || p.Producer.Type != string(genDb.ProducerTypeApi) {
		t.Fatalf("payload producer = %+v, want the API", p.Producer)
	}
	if p.Actor != nil || p.Type == "" {
		t.Fatalf("payload = %+v, want a typed event without an actor", p)
	}
	for _, row := range f.deliveries(t, all.ID) {
		if row.Status != webhooks.StatusSucceeded || row.DeliveredAt == nil || row.Attempts != 1 {
			t.Fatalf("delivery = %+v", row)
		}
	}
	if again := f.deliverDue(t.Context(), t, worker); again != 0 {
		t.Fatalf("redelivered %d succeeded deliveries", again)
	}
}

func TestDeploymentDeliveriesNameTheRequester(t *testing.T) {
	f := newFixture(t)
	hook, secret := f.webhook(t, f.workspaceID)
	got := newReceiver(t, secret)
	f.setURL(t, hook.ID, got.srv.URL)
	var resourceID, deploymentID uuid.UUID
	if err := f.pool.QueryRow(t.Context(), `
WITH a AS (
    INSERT INTO audit_log (action, workspace_id, principal_type, principal_id, principal_name, principal_email,
                           credential_type)
    VALUES ('deployment.requested', $1, 'user', $2, 'Ada Owner', 'owner@acme.test', 'session') RETURNING id
), e AS (
    INSERT INTO environments (workspace_id, slug, name, created_by) VALUES ($1, 'prod', 'prod', $2) RETURNING id
), r AS (
    INSERT INTO resources (workspace_id, slug, name, type, description, created_by)
    VALUES ($1, 'svc', 'svc', 'service', '', $2) RETURNING id
), d AS (
    INSERT INTO deployment_requests (resource_id, environment_id, spec, spec_version, trigger,
    requested_by_audit_id) SELECT r.id, e.id, '{}', 1, 'deploy', a.id FROM r, e, a RETURNING id
)
SELECT r.id, d.id FROM r, d`, f.workspaceID, f.userID).Scan(&resourceID, &deploymentID); err != nil {
		t.Fatal(err)
	}
	for _, observation := range []events.Observation{
		{Type: events.DeploymentReady, SubjectType: events.SubjectDeployment, SubjectID: &deploymentID},
		{Type: events.ResourceDegraded, SubjectType: events.SubjectResource, SubjectID: &resourceID},
	} {
		observation.WorkspaceID, observation.ResourceID = &f.workspaceID, &resourceID
		if err := events.Observe(t.Context(), f.queries, observation); err != nil {
			t.Fatal(err)
		}
	}

	if sent := f.deliverDue(t.Context(), t, f.worker(f.provider, true)); sent != 3 {
		t.Fatalf("sent %d deliveries, want 3", sent)
	}
	got.mu.Lock()
	defer got.mu.Unlock()
	payloads := map[string]webhooks.Payload{}
	for _, p := range got.payloads {
		payloads[p.Type] = p
	}
	for name, who := range map[string]*webhooks.Source{
		"deployment.ready initiator": payloads[events.DeploymentReady].Initiator,
		"deployment.requested actor": payloads[audit.DeploymentRequested].Actor,
	} {
		wantRequester(t, name, who, f.userID)
	}
	if degraded := payloads[events.ResourceDegraded].Initiator; degraded != nil {
		t.Fatalf("resource.degraded initiator = %+v, want none", degraded)
	}
}

func wantRequester(t *testing.T, name string, who *webhooks.Source, userID uuid.UUID) {
	t.Helper()
	if who == nil || who.Type != string(genDb.PrincipalTypeUser) {
		t.Fatalf("%s = %+v, want the requesting user", name, who)
	}
	if who.ID == nil || *who.ID != userID {
		t.Errorf("%s ID = %v, want %s", name, who.ID, userID)
	}
	if who.Name != "Ada Owner" {
		t.Errorf("%s name = %q, want the audit record's Ada Owner", name, who.Name)
	}
	if who.Email != "owner@acme.test" {
		t.Errorf("%s email = %q, want owner@acme.test", name, who.Email)
	}
}

func TestRejectedDeliveriesFailWithoutRetrying(t *testing.T) {
	for _, status := range []int{
		http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
		http.StatusNotFound, http.StatusGone, http.StatusUnprocessableEntity,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			assertRejectedDeliveryFails(t, status)
		})
	}
}

func assertRejectedDeliveryFails(t *testing.T, status int) {
	t.Helper()
	f := newFixture(t)
	hook, secret := f.webhook(t, f.workspaceID)
	r := newReceiver(t, secret)
	r.status.Store(int32(status))
	f.setURL(t, hook.ID, r.srv.URL)
	f.record(t, f.workspaceID, events.BuildFailed)
	worker := f.worker(f.provider, true)
	f.deliverDue(t.Context(), t, worker)
	row := f.deliveries(t, hook.ID)[0]
	if row.Status != webhooks.StatusFailed || row.Attempts != 1 || row.DeliveredAt != nil {
		t.Fatalf("rejected delivery = %+v, want failed after one attempt", row)
	}
	wantError := fmt.Sprintf("endpoint returned %d %s", status, http.StatusText(status))
	if row.LastError == nil || *row.LastError != wantError {
		t.Fatalf("last error = %v, want %q", row.LastError, wantError)
	}
	if state, _ := f.jobState(t, hook.ID); state != rivertype.JobStateCancelled {
		t.Fatalf("rejected delivery's job = %s, want it canceled", state)
	}
	if got := len(r.types()); got != 1 {
		t.Fatalf("receiver saw %d requests, want 1", got)
	}
}

func TestFailedDeliveriesRetryThenGiveUp(t *testing.T) {
	for _, status := range []int{
		http.StatusRequestTimeout, http.StatusTooManyRequests,
		http.StatusInternalServerError, http.StatusServiceUnavailable,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			assertDeliveryRetriesThenFails(t, status)
		})
	}
}

func assertDeliveryRetriesThenFails(t *testing.T, status int) {
	t.Helper()
	f := newFixture(t)
	hook, secret := f.webhook(t, f.workspaceID)
	r := newReceiver(t, secret)
	r.status.Store(int32(status))
	f.setURL(t, hook.ID, r.srv.URL)
	f.record(t, f.workspaceID, events.BuildFailed)
	worker := f.worker(f.provider, true)

	f.deliverDue(t.Context(), t, worker)
	row := f.deliveries(t, hook.ID)[0]
	if row.Status != webhooks.StatusPending || row.Attempts != 1 || row.LastError == nil ||
		*row.LastError != fmt.Sprintf("endpoint returned %d %s", status, http.StatusText(status)) {
		t.Fatalf("after one failure = %+v", row)
	}
	state, retryAt := f.jobState(t, hook.ID)
	wait := time.Until(retryAt)
	afterFirstDelay := wait > testConfig.RetryDelays[0]-5*time.Second && wait <= testConfig.RetryDelays[0]
	if state != rivertype.JobStateRetryable || !afterFirstDelay {
		t.Fatalf("job after one failure = %s in %s, want retryable in %s", state, wait, testConfig.RetryDelays[0])
	}

	for range 6 {
		f.deliverDue(t.Context(), t, worker)
	}
	row = f.deliveries(t, hook.ID)[0]
	if row.Status != webhooks.StatusFailed || row.Attempts != 7 {
		t.Fatalf("after giving up = %+v", row)
	}
	if state, _ = f.jobState(t, hook.ID); state != rivertype.JobStateCancelled {
		t.Fatalf("job after giving up = %s, want it canceled", state)
	}
	if got := len(r.types()); got != 7 {
		t.Fatalf("receiver saw %d attempts, want 7", got)
	}

	r.status.Store(http.StatusOK)
	f.record(t, f.workspaceID, events.BuildFailed)
	f.deliverDue(t.Context(), t, worker)
	if latest := f.deliveries(t, hook.ID)[0]; latest.Status != webhooks.StatusSucceeded {
		t.Fatalf("recovered endpoint delivery = %+v", latest)
	}
}

func TestOutcomeIsRecordedAfterShutdown(t *testing.T) {
	f := newFixture(t)
	hook, _ := f.webhook(t, f.workspaceID)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		cancel()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	f.setURL(t, hook.ID, srv.URL)
	f.record(t, f.workspaceID, events.BuildFailed)

	f.deliverDue(ctx, t, f.worker(f.provider, true))
	row := f.deliveries(t, hook.ID)[0]
	if row.Status == webhooks.StatusPending && row.LastError == nil {
		t.Fatalf("outcome not recorded: %+v", row)
	}
}

func TestDeliveriesCarryThePreviousSecretUntilItExpires(t *testing.T) {
	f := newFixture(t)
	hook, previous := f.webhook(t, f.workspaceID, events.BuildFailed)
	current := newSecret(t)
	key, _, _ := f.stored(t, hook.ID)
	sealed, err := webhooks.SealSecret(t.Context(), f.provider, hook.ID, key, current)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	if _, err = f.queries.RotateWorkspaceWebhookSecret(t.Context(), genDb.RotateWorkspaceWebhookSecretParams{
		ID: hook.ID, WorkspaceID: f.workspaceID, Secret: sealed, GraceSeconds: 3600,
	}); err != nil {
		t.Fatalf("rotate: %v", err)
	}
	_, storedCurrent, storedPrevious := f.stored(t, hook.ID)
	assertSealed(t, storedCurrent, current)
	assertSealed(t, storedPrevious, previous)
	type request struct {
		header http.Header
		body   []byte
	}
	requests := make(chan request, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, readErr := io.ReadAll(req.Body)
		if readErr != nil {
			t.Errorf("read body: %v", readErr)
		}
		requests <- request{header: req.Header.Clone(), body: body}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	f.setURL(t, hook.ID, srv.URL)
	worker := f.worker(f.provider, true)
	verifies := func(secret string, got request) bool {
		t.Helper()
		verifier, verifierErr := standardwebhooks.NewWebhook(secret)
		if verifierErr != nil {
			t.Fatalf("verifier: %v", verifierErr)
		}
		return verifier.Verify(got.body, got.header) == nil
	}
	receive := func() request {
		t.Helper()
		select {
		case got := <-requests:
			return got
		case <-time.After(deliveryTimeout):
			t.Fatal("timed out waiting for webhook delivery")
			return request{}
		}
	}
	deliver := func(expiresIn string) request {
		t.Helper()
		if _, execErr := f.pool.Exec(t.Context(),
			"UPDATE webhooks SET previous_secret_expires_at = NOW() + $1::interval WHERE id = $2",
			expiresIn, hook.ID); execErr != nil {
			t.Fatalf("set expiry: %v", execErr)
		}
		f.record(t, f.workspaceID, events.BuildFailed)
		f.deliverDue(t.Context(), t, worker)
		return receive()
	}

	during := deliver("1 hour")
	if !verifies(current, during) || !verifies(previous, during) {
		t.Fatalf("delivery during the grace period = %v, want signatures for both secrets",
			during.header.Values(standardwebhooks.HeaderWebhookSignature))
	}
	after := deliver("-1 second")
	if !verifies(current, after) || verifies(previous, after) {
		t.Fatalf("delivery after the grace period = %v, want only the current secret's signature",
			after.header.Values(standardwebhooks.HeaderWebhookSignature))
	}
	api := service.NewWebhookServer(f.pool, f.queries, f.provider, true, limits.Defaults())
	immediate, err := api.RotateWebhookSecret(f.owner(t), &webhookv1.RotateWebhookSecretRequest{
		WorkspaceId: f.workspaceID.String(), WebhookId: hook.ID.String(),
	})
	if err != nil {
		t.Fatal(err)
	}
	f.record(t, f.workspaceID, events.BuildFailed)
	f.deliverDue(t.Context(), t, worker)
	rotated := receive()
	if !verifies(immediate.GetSecret(), rotated) || verifies(current, rotated) {
		t.Fatalf("delivery after immediate rotation = %v, want only the new secret's signature",
			rotated.header.Values(standardwebhooks.HeaderWebhookSignature))
	}
}

func TestSigningKeyFailuresUseDeliveryRetries(t *testing.T) {
	f := newFixture(t)
	fake := transittest.New(t)
	provider := newKeyProvider(t, fake)
	f.provider = provider
	hook, secret := f.webhook(t, f.workspaceID)
	f.setURL(t, hook.ID, newReceiver(t, secret).srv.URL)
	f.record(t, f.workspaceID, events.BuildFailed)
	fake.FailRequests(len(testConfig.RetryDelays) + 1)
	worker := f.worker(provider.Provider, true)

	for attempt := 1; attempt <= len(testConfig.RetryDelays)+1; attempt++ {
		f.deliverDue(t.Context(), t, worker)
		row := f.deliveries(t, hook.ID)[0]
		wantStatus := webhooks.StatusPending
		if attempt > len(testConfig.RetryDelays) {
			wantStatus = webhooks.StatusFailed
		}
		if row.Status != wantStatus || row.Attempts != int32(attempt) || row.LastError == nil ||
			*row.LastError != webhooks.ErrSecretUnusable.Error() {
			t.Fatalf("attempt %d: status=%s attempts=%d error=%v", attempt, row.Status, row.Attempts, row.LastError)
		}
		t.Logf("provider HTTP 503: attempt=%d status=%s error=%s", attempt, row.Status, *row.LastError)
	}
	if state, _ := f.jobState(t, hook.ID); state != rivertype.JobStateCancelled {
		t.Fatalf("job after giving up = %s, want canceled", state)
	}
}

func TestDatabaseErrorsSnoozeDeliveries(t *testing.T) {
	for _, stage := range []string{"load", "record"} {
		t.Run(stage, func(t *testing.T) {
			f := newFixture(t)
			hook, _ := f.webhook(t, f.workspaceID)
			tx, err := f.pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				rollbackErr := tx.Rollback(context.Background())
				if rollbackErr != nil && !errors.Is(rollbackErr, pgx.ErrTxClosed) {
					t.Errorf("clean up delivery transaction: %v", rollbackErr)
				}
			})
			rollback := func() {
				if rollbackErr := tx.Rollback(t.Context()); rollbackErr != nil {
					t.Errorf("roll back delivery transaction: %v", rollbackErr)
				}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				rollback()
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(server.Close)
			f.setURL(t, hook.ID, server.URL)
			f.record(t, f.workspaceID, events.BuildFailed)
			id := f.deliveries(t, hook.ID)[0].ID
			if stage == "load" {
				rollback()
			}
			f.queries = genDb.New(tx)
			err = f.worker(f.provider, true).Work(t.Context(), &river.Job[webhooks.Args]{
				JobRow: &rivertype.JobRow{Attempt: 1}, Args: webhooks.Args{DeliveryID: id},
			})
			snooze, ok := errors.AsType[*river.JobSnoozeError](err)
			if !ok || snooze.Duration != testConfig.RetryDelays[0] {
				t.Fatalf("database failure during %s = %v, want a delivery snooze", stage, err)
			}
		})
	}
}

func TestProviderPermissionErrorsUseAnAttempt(t *testing.T) {
	f := newFixture(t)
	fake := transittest.New(t)
	provider := newKeyProvider(t, fake)
	f.provider = provider
	hook, _ := f.webhook(t, f.workspaceID)
	fake.ForgetToken()
	key := secretkeys.WrappedKey{Provider: hook.Provider, KeyID: hook.KekID, Bytes: hook.WrappedDek}
	_, err := webhooks.OpenSecrets(t.Context(), provider.Provider, hook.ID, key, hook.Secret)
	if !errors.Is(err, transit.ErrPermissionDenied) || errors.Is(err, secretkeys.ErrDecrypt) {
		t.Fatalf("open secret = %v, want a provider permission error without ErrDecrypt", err)
	}
	f.record(t, f.workspaceID, events.BuildFailed)
	f.deliverDue(t.Context(), t, f.worker(provider.Provider, true))
	row := f.deliveries(t, hook.ID)[0]
	if row.Status != webhooks.StatusPending || row.Attempts != 1 || row.LastError == nil ||
		*row.LastError != webhooks.ErrSecretUnusable.Error() {
		t.Fatalf("delivery with a provider permission error = %+v", row)
	}
}

func TestASecretThatDoesNotOpenUsesAnAttempt(t *testing.T) {
	f := newFixture(t)
	hook, _ := f.webhook(t, f.workspaceID)
	if _, err := f.pool.Exec(t.Context(),
		"UPDATE webhooks SET secret = set_byte(secret, 20, get_byte(secret, 20) # 1) WHERE id = $1",
		hook.ID); err != nil {
		t.Fatalf("corrupt secret: %v", err)
	}
	f.record(t, f.workspaceID, events.BuildFailed)
	f.deliverDue(t.Context(), t, f.worker(f.provider, true))
	row := f.deliveries(t, hook.ID)[0]
	if row.Status != webhooks.StatusPending || row.Attempts != 1 || row.LastError == nil ||
		*row.LastError != webhooks.ErrSecretUnusable.Error() {
		t.Fatalf("delivery with a corrupt secret = %+v", row)
	}
}

func TestAuditRecordDeliveriesCarryTheirChanges(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	hook, secret := f.webhook(t, f.workspaceID)
	receiver := newReceiver(t, secret)
	f.setURL(t, hook.ID, receiver.srv.URL)
	if err := audit.RecordSystem(t.Context(), f.queries, audit.Action{
		Name:        audit.ResourceUpdated,
		WorkspaceID: &f.workspaceID,
		Changes:     map[string]audit.Change{events.FieldName: {Before: "web", After: "storefront"}},
	}); err != nil {
		t.Fatalf("record: %v", err)
	}
	f.record(t, f.workspaceID, events.BuildFailed)
	if sent := f.deliverDue(t.Context(), t, f.worker(f.provider, true)); sent != 2 {
		t.Fatalf("sent %d deliveries, want two", sent)
	}
	receiver.mu.Lock()
	defer receiver.mu.Unlock()
	changes := map[string]string{}
	for _, p := range receiver.payloads {
		changes[p.Type] = string(p.Changes)
	}
	if got := changes[audit.ResourceUpdated]; got != `{"name":{"after":"storefront","before":"web"}}` {
		t.Fatalf("%s changes = %s, want the name before and after", audit.ResourceUpdated, got)
	}
	if got := changes[events.BuildFailed]; got != "" {
		t.Fatalf("%s changes = %s, want none", events.BuildFailed, got)
	}
}

// sameID reports whether id is set to want.
func sameID(id *uuid.UUID, want uuid.UUID) bool {
	return id != nil && *id == want
}
