package service

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/api/auth"
	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/secretkeys"
	"github.com/team-loco/loco/api/pkg/webhooksig"
	"github.com/team-loco/loco/api/webhooks"
	webhookv1 "github.com/team-loco/loco/gen/go/loco/webhook/v1"
)

const (
	receiverURL = "https://hooks.example.test/loco"
	installURL  = "https://install.example.test/loco"
)

type webhookFixture struct {
	pool        *pgxpool.Pool
	queries     *genDb.Queries
	provider    secretkeys.Provider
	resolver    *auth.Resolver
	owner       context.Context
	orgID       uuid.UUID
	workspaceID string
	otherID     string
}

func newWebhookFixture(t *testing.T) *webhookFixture {
	t.Helper()
	pool := dbtest.NewPool(t)
	queries := genDb.New(pool)
	f := &webhookFixture{
		pool:     pool,
		queries:  queries,
		provider: newTestKeyProvider(t, "k1"),
		resolver: openResolver(t, pool),
	}
	tn := seedTenant(t, pool, queries, "owner@corp.test", "corp")
	f.orgID = tn.orgID
	f.workspaceID = tn.workspace(t, "storefront").String()
	f.otherID = tn.workspace(t, "billing").String()
	f.owner = tn.owner(t)
	return f
}

func (f *webhookFixture) member(t *testing.T, sub string, scope genDb.Scope) context.Context {
	t.Helper()
	user := signUp(t, f.resolver, sub, sub+"@corp.test")
	if err := f.queries.AddUserScope(t.Context(), genDb.AddUserScopeParams{
		UserID:     user,
		EntityType: genDb.EntityTypeWorkspace,
		EntityID:   uuid.MustParse(f.workspaceID),
		Scope:      scope,
	}); err != nil {
		t.Fatalf("grant %s: %v", sub, err)
	}
	return scoped(t, f.queries, user)
}

func TestWebhookLifecycle(t *testing.T) {
	f := newWebhookFixture(t)
	s := NewWebhookServer(f.pool, f.queries, f.provider, false, limits.Defaults())

	for _, bad := range []string{"http://hooks.example.test/loco", "https://user:pw@hooks.example.test", "ftp://x.test"} {
		if _, err := s.CreateWebhook(f.owner, &webhookv1.CreateWebhookRequest{
			WorkspaceId: f.workspaceID, Url: bad,
		}); codeOf(err) != connect.CodeInvalidArgument {
			t.Fatalf("url %q accepted: %v", bad, err)
		}
	}

	created, err := s.CreateWebhook(f.owner, &webhookv1.CreateWebhookRequest{
		WorkspaceId: f.workspaceID, Url: receiverURL, EventTypes: []string{events.BuildCreated},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if !strings.HasPrefix(created.GetSecret(), "whsec_") || created.GetWebhook().GetUrl() != receiverURL {
		t.Fatalf("created = %+v", created)
	}
	hookID := created.GetWebhook().GetId()

	workspaceID := uuid.MustParse(f.workspaceID)
	for _, eventType := range []string{events.BuildCreated, events.BuildSucceeded} {
		if recordErr := events.Observe(
			f.owner,
			f.queries,
			events.Observation{Type: eventType, WorkspaceID: &workspaceID},
		); recordErr != nil {
			t.Fatalf("record %s: %v", eventType, recordErr)
		}
	}
	deliveries, err := s.ListWebhookDeliveries(f.owner, &webhookv1.ListWebhookDeliveriesRequest{
		WorkspaceId: f.workspaceID, WebhookId: hookID,
	})
	if err != nil || len(deliveries.GetDeliveries()) != 1 {
		t.Fatalf("deliveries = %+v (%v)", deliveries, err)
	}
	if d := deliveries.GetDeliveries()[0]; d.GetEventType() != events.BuildCreated ||
		d.GetStatus() != webhooks.StatusPending {
		t.Fatalf("delivery = %+v", d)
	}

	listed, err := s.ListWebhooks(
		f.owner,
		&webhookv1.ListWebhooksRequest{WorkspaceId: f.workspaceID},
	)
	if err != nil || len(listed.GetWebhooks()) != 1 {
		t.Fatalf("list = %+v (%v)", listed, err)
	}

	remove := &webhookv1.DeleteWebhookRequest{WorkspaceId: f.workspaceID, WebhookId: hookID}
	if _, deleteErr := s.DeleteWebhook(f.owner, remove); deleteErr != nil {
		t.Fatalf("delete: %v", deleteErr)
	}
	if _, deleteErr := s.DeleteWebhook(f.owner, remove); codeOf(deleteErr) != connect.CodeNotFound {
		t.Fatalf("second delete: %v", deleteErr)
	}

	all := dbtest.AuditRecords(t, f.pool)
	var recorded []genDb.AuditLog
	for _, e := range all {
		if strings.HasPrefix(e.Action, "webhook.") {
			recorded = append(recorded, e)
		}
	}
	actions := make([]string, len(recorded))
	for i, e := range recorded {
		actions[i] = e.Action
	}
	if !slices.Equal(actions, []string{audit.WebhookCreated, audit.WebhookDeleted}) {
		t.Fatalf("webhook records = %v, want created then deleted", actions)
	}
	for _, e := range recorded {
		if !sameScope(e, workspaceID, f.orgID) {
			t.Fatalf("%s recorded workspace %v org %v", e.Action, e.WorkspaceID, e.OrgID)
		}
	}
}

func TestWorkspaceWebhooksRequireWorkspaceAdmin(t *testing.T) {
	t.Parallel()
	f := newWebhookFixture(t)
	s := NewWebhookServer(f.pool, f.queries, f.provider, false, limits.Defaults())
	admin := f.member(t, "admin", genDb.ScopeAdmin)
	writer := f.member(t, "writer", genDb.ScopeWrite)

	created, err := s.CreateWebhook(admin, &webhookv1.CreateWebhookRequest{
		WorkspaceId: f.workspaceID, Url: receiverURL,
	})
	if err != nil {
		t.Fatalf("workspace admin create: %v", err)
	}
	hookID := created.GetWebhook().GetId()
	listed, err := s.ListWebhooks(admin, &webhookv1.ListWebhooksRequest{WorkspaceId: f.workspaceID})
	if err != nil || len(listed.GetWebhooks()) != 1 {
		t.Fatalf("workspace admin list = %+v (%v)", listed, err)
	}

	if _, createErr := s.CreateWebhook(writer, &webhookv1.CreateWebhookRequest{
		WorkspaceId: f.workspaceID, Url: receiverURL,
	}); codeOf(createErr) != connect.CodePermissionDenied {
		t.Fatalf("writer created a webhook: %v", createErr)
	}
	if _, listErr := s.ListWebhooks(writer, &webhookv1.ListWebhooksRequest{
		WorkspaceId: f.workspaceID,
	}); codeOf(listErr) != connect.CodePermissionDenied {
		t.Fatalf("writer listed webhooks: %v", listErr)
	}
	if _, deleteErr := s.DeleteWebhook(writer, &webhookv1.DeleteWebhookRequest{
		WorkspaceId: f.workspaceID, WebhookId: hookID,
	}); codeOf(deleteErr) != connect.CodePermissionDenied {
		t.Fatalf("writer deleted a webhook: %v", deleteErr)
	}
	if _, rotateErr := s.RotateWebhookSecret(writer, &webhookv1.RotateWebhookSecretRequest{
		WorkspaceId: f.workspaceID, WebhookId: hookID,
	}); codeOf(rotateErr) != connect.CodePermissionDenied {
		t.Fatalf("writer rotated a webhook secret: %v", rotateErr)
	}
	if _, updateErr := s.UpdateWebhook(writer, &webhookv1.UpdateWebhookRequest{
		WorkspaceId: f.workspaceID, WebhookId: hookID, Url: receiverURL,
	}); codeOf(updateErr) != connect.CodePermissionDenied {
		t.Fatalf("writer updated a webhook: %v", updateErr)
	}
	if _, otherErr := s.ListWebhooks(admin, &webhookv1.ListWebhooksRequest{
		WorkspaceId: f.otherID,
	}); codeOf(otherErr) != connect.CodePermissionDenied {
		t.Fatalf("workspace admin listed another workspace's webhooks: %v", otherErr)
	}
	if _, crossErr := s.DeleteWebhook(f.owner, &webhookv1.DeleteWebhookRequest{
		WorkspaceId: f.otherID, WebhookId: hookID,
	}); codeOf(crossErr) != connect.CodeNotFound {
		t.Fatalf("webhook deleted through another workspace: %v", crossErr)
	}

	if _, deleteErr := s.DeleteWebhook(admin, &webhookv1.DeleteWebhookRequest{
		WorkspaceId: f.workspaceID, WebhookId: hookID,
	}); deleteErr != nil {
		t.Fatalf("workspace admin delete: %v", deleteErr)
	}
}

func TestWebhookLimitIsPerWorkspace(t *testing.T) {
	t.Parallel()
	f := newWebhookFixture(t)
	s := NewWebhookServer(f.pool, f.queries, f.provider, false, limits.Defaults())
	create := &webhookv1.CreateWebhookRequest{WorkspaceId: f.workspaceID, Url: receiverURL}
	for i := range defaultWebhookLimit {
		if _, err := s.CreateWebhook(f.owner, create); err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
	}
	if _, err := s.CreateWebhook(f.owner, create); codeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("webhook over the limit: %v", err)
	}
	if _, err := s.CreateWebhook(f.owner, &webhookv1.CreateWebhookRequest{
		WorkspaceId: f.otherID, Url: receiverURL,
	}); err != nil {
		t.Fatalf("another workspace hit the first workspace's limit: %v", err)
	}

	local := NewWebhookServer(f.pool, f.queries, f.provider, true, limits.Defaults())
	if _, err := local.CreateWebhook(f.owner, &webhookv1.CreateWebhookRequest{
		WorkspaceId: f.workspaceID, Url: "http://localhost:3000/hook",
	}); codeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("http url with private networks allowed should reach the limit check: %v", err)
	}
}

func TestWebhookChangesFailWithoutTheirEvent(t *testing.T) {
	t.Parallel()
	f := newWebhookFixture(t)
	s := NewWebhookServer(f.pool, f.queries, f.provider, false, limits.Defaults())
	if _, err := f.pool.Exec(t.Context(), failEventInsertsSQL); err != nil {
		t.Fatalf("install failing trigger: %v", err)
	}
	if _, err := s.CreateWebhook(f.owner, &webhookv1.CreateWebhookRequest{
		WorkspaceId: f.workspaceID, Url: receiverURL,
	}); err == nil {
		t.Fatal("create succeeded without its event")
	}
	hooks, err := f.queries.ListWorkspaceWebhooks(t.Context(), uuid.MustParse(f.workspaceID))
	if err != nil || len(hooks) != 0 {
		t.Fatalf("webhooks after failed create = %+v (%v)", hooks, err)
	}
}

func TestWorkspaceWebhookAPIHidesInstallWebhooks(t *testing.T) {
	t.Parallel()
	f := newWebhookFixture(t)
	s := NewWebhookServer(f.pool, f.queries, f.provider, false, limits.Defaults())
	secret, err := webhooksig.NewSecret()
	if err != nil {
		t.Fatalf("secret: %v", err)
	}
	if syncErr := dbtest.SeedInstallWebhooks(t.Context(), f.pool, f.provider, []dbtest.Webhook{
		{URL: installURL, Secret: secret, EventTypes: []string{}},
	}); syncErr != nil {
		t.Fatalf("sync: %v", syncErr)
	}
	var installID string
	if scanErr := f.pool.QueryRow(
		t.Context(),
		"SELECT id::text FROM webhooks WHERE kind = 'install'",
	).Scan(&installID); scanErr != nil {
		t.Fatalf("install webhook: %v", scanErr)
	}
	created, err := s.CreateWebhook(f.owner, &webhookv1.CreateWebhookRequest{
		WorkspaceId: f.workspaceID, Url: receiverURL,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	listed, err := s.ListWebhooks(f.owner, &webhookv1.ListWebhooksRequest{
		WorkspaceId: f.workspaceID,
	})
	if err != nil || len(listed.GetWebhooks()) != 1 ||
		listed.GetWebhooks()[0].GetId() != created.GetWebhook().GetId() {
		t.Fatalf("list = %+v (%v)", listed, err)
	}
	if _, deliveriesErr := s.ListWebhookDeliveries(f.owner, &webhookv1.ListWebhookDeliveriesRequest{
		WorkspaceId: f.workspaceID, WebhookId: installID,
	}); codeOf(deliveriesErr) != connect.CodeNotFound {
		t.Fatalf("install webhook deliveries through the workspace API: %v", deliveriesErr)
	}
	if _, deleteErr := s.DeleteWebhook(f.owner, &webhookv1.DeleteWebhookRequest{
		WorkspaceId: f.workspaceID, WebhookId: installID,
	}); codeOf(deleteErr) != connect.CodeNotFound {
		t.Fatalf("install webhook deleted through the workspace API: %v", deleteErr)
	}
	var remaining int
	if countErr := f.pool.QueryRow(
		t.Context(),
		"SELECT count(*) FROM webhooks WHERE kind = 'install'",
	).Scan(&remaining); countErr != nil || remaining != 1 {
		t.Fatalf("install webhooks after workspace delete = %d (%v)", remaining, countErr)
	}
	count, err := f.queries.CountWorkspaceWebhooks(t.Context(), uuid.MustParse(f.workspaceID))
	if err != nil || count != 1 {
		t.Fatalf("workspace webhook count = %d (%v)", count, err)
	}
}

func TestUpdateWebhookReroutesPendingDeliveriesAndFiltersNewEvents(t *testing.T) {
	f := newWebhookFixture(t)
	s := NewWebhookServer(f.pool, f.queries, f.provider, false, limits.Defaults())
	created, err := s.CreateWebhook(f.owner, &webhookv1.CreateWebhookRequest{
		WorkspaceId: f.workspaceID, Url: receiverURL, EventTypes: []string{events.BuildCreated},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	hookID := created.GetWebhook().GetId()
	workspaceID := uuid.MustParse(f.workspaceID)
	record := func(eventType string) {
		t.Helper()
		recordErr := events.Observe(f.owner, f.queries, events.Observation{Type: eventType, WorkspaceID: &workspaceID})
		if recordErr != nil {
			t.Fatalf("record %s: %v", eventType, recordErr)
		}
	}
	record(events.BuildCreated)

	if _, badErr := s.UpdateWebhook(f.owner, &webhookv1.UpdateWebhookRequest{
		WorkspaceId: f.workspaceID, WebhookId: hookID, Url: "http://hooks.example.test/loco",
	}); codeOf(badErr) != connect.CodeInvalidArgument {
		t.Fatalf("http url accepted: %v", badErr)
	}
	if _, crossErr := s.UpdateWebhook(f.owner, &webhookv1.UpdateWebhookRequest{
		WorkspaceId: f.otherID, WebhookId: hookID, Url: receiverURL,
	}); codeOf(crossErr) != connect.CodeNotFound {
		t.Fatalf("webhook updated through another workspace: %v", crossErr)
	}

	const movedURL = "https://moved.example.test/loco"
	updated, err := s.UpdateWebhook(f.owner, &webhookv1.UpdateWebhookRequest{
		WorkspaceId: f.workspaceID, WebhookId: hookID, Url: movedURL, EventTypes: []string{events.BuildSucceeded},
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	w := updated.GetWebhook()
	if w.GetId() != hookID || w.GetUrl() != movedURL {
		t.Fatalf("updated = %+v, want %s at %s", w, hookID, movedURL)
	}
	if !slices.Equal(w.GetEventTypes(), []string{events.BuildSucceeded}) {
		t.Fatalf("updated event types = %v, want only %s", w.GetEventTypes(), events.BuildSucceeded)
	}
	record(events.BuildCreated)
	record(events.BuildSucceeded)

	deliveries, err := s.ListWebhookDeliveries(f.owner, &webhookv1.ListWebhookDeliveriesRequest{
		WorkspaceId: f.workspaceID, WebhookId: hookID,
	})
	if err != nil {
		t.Fatalf("deliveries: %v", err)
	}
	types := make([]string, 0, len(deliveries.GetDeliveries()))
	for _, d := range deliveries.GetDeliveries() {
		types = append(types, d.GetEventType())
	}
	if !slices.Equal(types, []string{events.BuildSucceeded, events.BuildCreated}) {
		t.Fatalf("delivered event types newest first = %v", types)
	}
	earliest := deliveries.GetDeliveries()[1]
	payload, err := f.queries.GetWebhookDeliveryPayload(t.Context(), uuid.MustParse(earliest.GetId()))
	if err != nil || payload.Url != movedURL {
		t.Fatalf("pending delivery sends to %q (%v), want %q", payload.Url, err, movedURL)
	}

	all := dbtest.AuditRecords(t, f.pool)
	var changes int
	for _, e := range all {
		if e.Action == audit.WebhookUpdated && targets(e, hookID) {
			changes++
		}
	}
	if changes != 1 {
		t.Fatalf("%s events = %d, want 1", audit.WebhookUpdated, changes)
	}
}

func TestWebhookDeliveriesPageAndFilterByStatus(t *testing.T) {
	t.Parallel()
	f := newWebhookFixture(t)
	s := NewWebhookServer(f.pool, f.queries, f.provider, false, limits.Defaults())
	created, err := s.CreateWebhook(f.owner, &webhookv1.CreateWebhookRequest{
		WorkspaceId: f.workspaceID, Url: receiverURL,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	hookID := created.GetWebhook().GetId()
	workspaceID := uuid.MustParse(f.workspaceID)
	for range 3 {
		event := events.Observation{Type: events.BuildStarted, WorkspaceID: &workspaceID}
		if recordErr := events.Observe(f.owner, f.queries, event); recordErr != nil {
			t.Fatalf("record: %v", recordErr)
		}
	}
	list := func(t *testing.T, req *webhookv1.ListWebhookDeliveriesRequest) *webhookv1.ListWebhookDeliveriesResponse {
		t.Helper()
		req.WorkspaceId, req.WebhookId = f.workspaceID, hookID
		resp, listErr := s.ListWebhookDeliveries(f.owner, req)
		if listErr != nil {
			t.Fatalf("list: %v", listErr)
		}
		return resp
	}
	all := list(t, &webhookv1.ListWebhookDeliveriesRequest{})
	if len(all.GetDeliveries()) != 4 || all.GetNextPageToken() != "" {
		t.Fatalf("deliveries = %d, next = %q; want the creation event and three updates on one page",
			len(all.GetDeliveries()), all.GetNextPageToken())
	}
	failedID := all.GetDeliveries()[1].GetId()
	if _, execErr := f.pool.Exec(t.Context(), `UPDATE webhook_deliveries
		SET status = 'failed'
		WHERE id = $1`, failedID); execErr != nil {
		t.Fatalf("fail delivery: %v", execErr)
	}

	retryID := all.GetDeliveries()[2].GetId()
	if _, updateErr := f.pool.Exec(t.Context(), `UPDATE webhook_deliveries SET
  status = CASE WHEN id = $1 THEN 'succeeded' ELSE status END,
  last_error = CASE WHEN id = $2 THEN 'retry needed' ELSE last_error END
  WHERE webhook_id = $3`, all.GetDeliveries()[3].GetId(), retryID, hookID); updateErr != nil {
		t.Fatal(updateErr)
	}
	for _, status := range []string{"", webhooks.StatusPending, webhooks.StatusSucceeded} {
		req := &webhookv1.ListWebhookDeliveriesRequest{
			Failing: true, Status: status, PageSize: 1, IncludeTotalCount: true,
		}
		var ids []string
		matching := int32(2)
		if status == webhooks.StatusPending {
			matching = 1
		}
		if status == webhooks.StatusSucceeded {
			matching = 0
		}
		for {
			response := list(t, req)
			counted := req.GetIncludeTotalCount()
			if counted && (response.GetAllCount() != 4 || response.GetFailingCount() != 2 ||
				response.GetTotalCount() != matching) ||
				!counted && (response.GetAllCount() != 0 || response.GetTotalCount() != 0) {
				t.Fatalf("delivery counts = %v", response)
			}
			req.IncludeTotalCount = false
			for _, delivery := range response.GetDeliveries() {
				ids = append(ids, delivery.GetId())
			}
			req.PageToken = response.GetNextPageToken()
			if req.GetPageToken() == "" {
				break
			}
		}
		if int32(len(ids)) != matching {
			t.Fatalf("failing %q: deliveries = %v", status, ids)
		}
	}

	type deliveryResult struct {
		id        string
		lastError string
	}
	for status, want := range map[string][]deliveryResult{
		webhooks.StatusFailed:    {{id: failedID}},
		webhooks.StatusSucceeded: {{id: all.GetDeliveries()[3].GetId()}},
		webhooks.StatusPending:   {{id: all.GetDeliveries()[0].GetId()}, {id: retryID, lastError: "retry needed"}},
	} {
		deliveries := list(t, &webhookv1.ListWebhookDeliveriesRequest{Status: status}).GetDeliveries()
		var got []deliveryResult
		for _, delivery := range deliveries {
			got = append(got, deliveryResult{id: delivery.GetId(), lastError: delivery.GetLastError()})
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s deliveries = %+v, want %+v", status, got, want)
		}
	}

	newestFirst := make([]string, 0, len(all.GetDeliveries()))
	for _, d := range all.GetDeliveries() {
		newestFirst = append(newestFirst, d.GetId())
	}
	page := func(t *testing.T, token string) ([]string, string) {
		t.Helper()
		resp := list(t, &webhookv1.ListWebhookDeliveriesRequest{PageSize: 1, PageToken: token})
		ids := make([]string, 0, len(resp.GetDeliveries()))
		for _, d := range resp.GetDeliveries() {
			ids = append(ids, d.GetId())
		}
		return ids, resp.GetNextPageToken()
	}
	deleteRow := func(t *testing.T, id string) {
		t.Helper()
		if _, execErr := f.pool.Exec(t.Context(), "DELETE FROM webhook_deliveries WHERE id = $1", id); execErr != nil {
			t.Fatal(execErr)
		}
	}
	assertPagingSurvivesDeletingTheCursorRow(t, newestFirst, page, deleteRow)
}

func TestRedeliverWebhookDeliveryRequeuesFinishedDeliveries(t *testing.T) {
	t.Parallel()
	f := newWebhookFixture(t)
	s := NewWebhookServer(f.pool, f.queries, f.provider, false, limits.Defaults())
	hook := func(url string) string {
		t.Helper()
		created, err := s.CreateWebhook(f.owner, &webhookv1.CreateWebhookRequest{WorkspaceId: f.workspaceID, Url: url})
		if err != nil {
			t.Fatalf("create: %v", err)
		}
		return created.GetWebhook().GetId()
	}
	hookID := hook(receiverURL)
	otherHookID := hook(installURL)
	deliveries, err := s.ListWebhookDeliveries(f.owner, &webhookv1.ListWebhookDeliveriesRequest{
		WorkspaceId: f.workspaceID, WebhookId: hookID,
	})
	if err != nil || len(deliveries.GetDeliveries()) == 0 {
		t.Fatalf("deliveries = %+v (%v)", deliveries, err)
	}
	deliveryID := deliveries.GetDeliveries()[0].GetId()
	redeliver := func(webhookID string) error {
		_, redeliverErr := s.RedeliverWebhookDelivery(f.owner, &webhookv1.RedeliverWebhookDeliveryRequest{
			WorkspaceId: f.workspaceID, WebhookId: webhookID, DeliveryId: deliveryID,
		})
		return redeliverErr
	}

	if redeliverErr := redeliver(hookID); codeOf(redeliverErr) != connect.CodeFailedPrecondition {
		t.Fatalf("pending delivery redelivered: %v", redeliverErr)
	}
	if _, execErr := f.pool.Exec(t.Context(), `UPDATE webhook_deliveries
		SET status = 'failed', attempts = 7, last_error = 'endpoint returned 503',
		    next_attempt_at = NOW() + INTERVAL '1 day'
		WHERE id = $1`, deliveryID); execErr != nil {
		t.Fatalf("fail delivery: %v", execErr)
	}
	if redeliverErr := redeliver(otherHookID); codeOf(redeliverErr) != connect.CodeNotFound {
		t.Fatalf("delivery redelivered through another webhook: %v", redeliverErr)
	}
	queuedBefore := deliveryJobs(t, f.pool, deliveryID)
	if redeliverErr := redeliver(hookID); redeliverErr != nil {
		t.Fatalf("redeliver: %v", redeliverErr)
	}
	if queued := deliveryJobs(t, f.pool, deliveryID); queued != queuedBefore+1 {
		t.Fatalf("delivery jobs = %d after redelivery, want %d", queued, queuedBefore+1)
	}

	var status string
	var attempts int
	var due, cleared bool
	if scanErr := f.pool.QueryRow(t.Context(), `SELECT status, attempts, next_attempt_at <= NOW(),
		    last_error IS NULL
		FROM webhook_deliveries WHERE id = $1`, deliveryID).Scan(&status, &attempts, &due, &cleared); scanErr != nil {
		t.Fatalf("delivery: %v", scanErr)
	}
	if status != webhooks.StatusPending || attempts != 0 || !due || !cleared {
		t.Fatalf("redelivered = %s after %d attempts, due %t, cleared %t", status, attempts, due, cleared)
	}
}

// deliveryJobs counts the River jobs queued to send the delivery.
func deliveryJobs(t *testing.T, pool *pgxpool.Pool, deliveryID string) int {
	t.Helper()
	var queued int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM river_job
		WHERE kind = 'webhook_delivery' AND state = 'available' AND args->>'delivery_id' = $1`, deliveryID,
	).Scan(&queued); err != nil {
		t.Fatalf("delivery jobs: %v", err)
	}
	return queued
}

func TestSendTestEventReachesOnlyItsWebhook(t *testing.T) {
	t.Parallel()
	f := newWebhookFixture(t)
	s := NewWebhookServer(f.pool, f.queries, f.provider, false, limits.Defaults())
	secret, err := webhooksig.NewSecret()
	if err != nil {
		t.Fatalf("secret: %v", err)
	}
	if syncErr := dbtest.SeedInstallWebhooks(t.Context(), f.pool, f.provider, []dbtest.Webhook{
		{URL: installURL, Secret: secret, EventTypes: []string{}},
	}); syncErr != nil {
		t.Fatalf("sync: %v", syncErr)
	}
	create := func(types ...string) string {
		t.Helper()
		created, createErr := s.CreateWebhook(f.owner, &webhookv1.CreateWebhookRequest{
			WorkspaceId: f.workspaceID, Url: receiverURL, EventTypes: types,
		})
		if createErr != nil {
			t.Fatalf("create: %v", createErr)
		}
		return created.GetWebhook().GetId()
	}
	tested := create(events.BuildCreated)
	sibling := create()

	if _, sendErr := s.SendTestEvent(f.owner, &webhookv1.SendTestEventRequest{
		WorkspaceId: f.otherID, WebhookId: tested,
	}); codeOf(sendErr) != connect.CodeNotFound {
		t.Fatalf("test event sent through another workspace: %v", sendErr)
	}
	if _, sendErr := s.SendTestEvent(f.owner, &webhookv1.SendTestEventRequest{
		WorkspaceId: f.workspaceID, WebhookId: tested,
	}); sendErr != nil {
		t.Fatalf("send test event: %v", sendErr)
	}

	var receivers []string
	rows, err := f.pool.Query(t.Context(), `SELECT d.webhook_id::text FROM webhook_deliveries d
		JOIN audit_log a ON a.seq = d.audit_seq WHERE a.action = $1`, audit.WebhookTest)
	if err != nil {
		t.Fatalf("test deliveries: %v", err)
	}
	for rows.Next() {
		var id string
		if scanErr := rows.Scan(&id); scanErr != nil {
			t.Fatalf("scan: %v", scanErr)
		}
		receivers = append(receivers, id)
	}
	if rows.Err() != nil || len(receivers) != 1 || receivers[0] != tested {
		t.Fatalf("test event delivered to %v (%v), want only %s and not %s or the install webhook",
			receivers, rows.Err(), tested, sibling)
	}
}

func TestRotateWebhookSecretKeepsThePreviousSecretForTheGracePeriod(t *testing.T) {
	f := newWebhookFixture(t)
	s := NewWebhookServer(f.pool, f.queries, f.provider, false, limits.Defaults())
	created, err := s.CreateWebhook(f.owner, &webhookv1.CreateWebhookRequest{
		WorkspaceId: f.workspaceID, Url: receiverURL,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	hookID := created.GetWebhook().GetId()
	rotate := func(grace int32) *webhookv1.RotateWebhookSecretResponse {
		t.Helper()
		rotated, rotateErr := s.RotateWebhookSecret(f.owner, &webhookv1.RotateWebhookSecretRequest{
			WorkspaceId: f.workspaceID, WebhookId: hookID, GracePeriodSeconds: grace,
		})
		if rotateErr != nil {
			t.Fatalf("rotate: %v", rotateErr)
		}
		return rotated
	}
	stored := func() genDb.Webhook {
		t.Helper()
		row, getErr := f.queries.GetWebhook(t.Context(), genDb.GetWebhookParams{
			ID: uuid.MustParse(
				hookID,
			),
			Kind:        genDb.WebhookKindWorkspace,
			WorkspaceID: new(uuid.MustParse(f.workspaceID)),
		})
		if getErr != nil {
			t.Fatalf("get: %v", getErr)
		}
		return row
	}

	if _, crossErr := s.RotateWebhookSecret(f.owner, &webhookv1.RotateWebhookSecretRequest{
		WorkspaceId: f.otherID, WebhookId: hookID,
	}); codeOf(crossErr) != connect.CodeNotFound {
		t.Fatalf("secret rotated through another workspace: %v", crossErr)
	}

	const hour = 3600
	graced := rotate(hour)
	if !strings.HasPrefix(graced.GetSecret(), "whsec_") || graced.GetSecret() == created.GetSecret() {
		t.Fatalf("rotated secret = %q", graced.GetSecret())
	}
	row := stored()
	if got := f.open(t, row, row.Secret, row.PreviousSecret); !slices.Equal(
		got, []string{graced.GetSecret(), created.GetSecret()},
	) {
		t.Fatalf("stored secrets open to %q", got)
	}
	expires := graced.GetWebhook().GetPreviousSecretExpiresAt().AsTime()

	immediate := rotate(0)
	if row = stored(); f.open(t, row, row.Secret)[0] != immediate.GetSecret() || row.PreviousSecret != nil ||
		immediate.GetWebhook().GetPreviousSecretExpiresAt() != nil {
		t.Fatalf("after rotating without a grace period = %+v", row)
	}

	var rotations []genDb.AuditLog
	for _, e := range dbtest.AuditRecords(t, f.pool) {
		if e.Action == audit.WebhookSecretRotated && targets(e, hookID) {
			rotations = append(rotations, e)
		}
	}
	if len(rotations) != 2 {
		t.Fatalf("%s events = %d, want 2", audit.WebhookSecretRotated, len(rotations))
	}
	if grace := expires.Sub(rotations[0].OccurredAt); grace != hour*time.Second {
		t.Fatalf("previous secret expires %s after the rotation, want an hour", grace)
	}
}

func (f *webhookFixture) open(t *testing.T, row genDb.Webhook, sealed ...[]byte) []string {
	t.Helper()
	key := secretkeys.WrappedKey{Provider: row.Provider, KeyID: row.KekID, Bytes: row.WrappedDek}
	secrets, err := webhooks.OpenSecrets(t.Context(), f.provider, row.ID, key, sealed...)
	if err != nil {
		t.Fatalf("open stored secrets: %v", err)
	}
	return secrets
}

func TestWebhookNameIsOptionalAndUpdatable(t *testing.T) {
	f := newWebhookFixture(t)
	const renamed = "Paging"
	s := NewWebhookServer(f.pool, f.queries, f.provider, false, limits.Defaults())
	named, err := s.CreateWebhook(f.owner, &webhookv1.CreateWebhookRequest{
		WorkspaceId: f.workspaceID, Url: receiverURL, Name: "Billing alerts",
	})
	if err != nil {
		t.Fatalf("create named: %v", err)
	}
	unnamed, err := s.CreateWebhook(
		f.owner,
		&webhookv1.CreateWebhookRequest{WorkspaceId: f.workspaceID, Url: receiverURL},
	)
	if err != nil {
		t.Fatalf("create unnamed: %v", err)
	}
	if named.GetWebhook().GetName() != "Billing alerts" || unnamed.GetWebhook().GetName() != "" {
		t.Fatalf("names = %q, %q", named.GetWebhook().GetName(), unnamed.GetWebhook().GetName())
	}
	updated, err := s.UpdateWebhook(f.owner, &webhookv1.UpdateWebhookRequest{
		WorkspaceId: f.workspaceID, WebhookId: named.GetWebhook().GetId(), Url: receiverURL, Name: renamed,
	})
	if err != nil || updated.GetWebhook().GetName() != renamed {
		t.Fatalf("update name = %+v (%v)", updated, err)
	}
	listed, err := s.ListWebhooks(f.owner, &webhookv1.ListWebhooksRequest{WorkspaceId: f.workspaceID})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, w := range listed.GetWebhooks() {
		got[w.GetId()] = w.GetName()
	}
	if got[named.GetWebhook().GetId()] != renamed || got[unnamed.GetWebhook().GetId()] != "" {
		t.Fatalf("listed names = %v", got)
	}
}

// sameScope reports whether a record belongs to the workspace in the organization.
func sameScope(e genDb.AuditLog, workspaceID, orgID uuid.UUID) bool {
	if e.WorkspaceID == nil || e.OrgID == nil {
		return false
	}
	return *e.WorkspaceID == workspaceID && *e.OrgID == orgID
}

// targets reports whether a record's target is id.
func targets(e genDb.AuditLog, id string) bool {
	return e.TargetID != nil && e.TargetID.String() == id
}

func TestWebhookSubscriptionsAcceptEventTypesAndAuditActionsOnly(t *testing.T) {
	f := newWebhookFixture(t)
	s := NewWebhookServer(f.pool, f.queries, f.provider, false, limits.Defaults())
	both := []string{events.BuildFailed, audit.EnvironmentCreated}
	created, err := s.CreateWebhook(f.owner, &webhookv1.CreateWebhookRequest{
		WorkspaceId: f.workspaceID, Url: receiverURL, EventTypes: both,
	})
	if err != nil {
		t.Fatalf("create with an event type and an audit action: %v", err)
	}
	hookID := created.GetWebhook().GetId()
	_, err = s.CreateWebhook(f.owner, &webhookv1.CreateWebhookRequest{
		WorkspaceId: f.workspaceID, Url: receiverURL, EventTypes: []string{events.BuildFailed, unknownRecordType},
	})
	if codeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("create with an unknown name = %v, want InvalidArgument", err)
	}
	_, err = s.UpdateWebhook(f.owner, &webhookv1.UpdateWebhookRequest{
		WorkspaceId: f.workspaceID, WebhookId: hookID, Url: receiverURL, EventTypes: []string{unknownRecordType},
	})
	if codeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("update with an unknown name = %v, want InvalidArgument", err)
	}
	updated, err := s.UpdateWebhook(f.owner, &webhookv1.UpdateWebhookRequest{
		WorkspaceId: f.workspaceID, WebhookId: hookID, Url: receiverURL, EventTypes: []string{audit.ResourceScaled},
	})
	if err != nil {
		t.Fatalf("update with an audit action: %v", err)
	}
	if got := updated.GetWebhook().GetEventTypes(); !slices.Equal(got, []string{audit.ResourceScaled}) {
		t.Fatalf("event types = %v", got)
	}
}

func TestInstallWebhooksRequireSystemAdmin(t *testing.T) {
	t.Parallel()
	a, admin := newSystemRoleAPI(t)
	reader := a.signUp(t, configReaderSubject)
	member := a.signUp(t, "workspace-admin")
	server := NewWebhookServer(a.pool, a.queries, newTestKeyProvider(t, "k1"), false, limits.Defaults())
	created, err := server.CreateWebhook(
		scoped(t, a.queries, admin.id),
		&webhookv1.CreateWebhookRequest{Installation: true, Url: installURL},
	)
	if err != nil {
		t.Fatal(err)
	}
	id := created.GetWebhook().GetId()
	callers := map[string]context.Context{
		"system reader": scoped(t, a.queries, reader.id),
		"ordinary user": scoped(t, a.queries, member.id),
	}
	for name, caller := range callers {
		t.Run(name, func(t *testing.T) {
			calls := []func() error{
				func() error {
					_, err := server.CreateWebhook(
						caller,
						&webhookv1.CreateWebhookRequest{Installation: true, Url: receiverURL},
					)
					return err
				},
				func() error {
					_, err := server.ListWebhooks(caller, &webhookv1.ListWebhooksRequest{Installation: true})
					return err
				},
				func() error {
					_, err := server.UpdateWebhook(
						caller,
						&webhookv1.UpdateWebhookRequest{Installation: true, WebhookId: id, Url: receiverURL},
					)
					return err
				},
				func() error {
					_, err := server.DeleteWebhook(
						caller,
						&webhookv1.DeleteWebhookRequest{Installation: true, WebhookId: id},
					)
					return err
				},
				func() error {
					_, err := server.RotateWebhookSecret(
						caller,
						&webhookv1.RotateWebhookSecretRequest{Installation: true, WebhookId: id},
					)
					return err
				},
				func() error {
					_, err := server.ListWebhookDeliveries(
						caller,
						&webhookv1.ListWebhookDeliveriesRequest{Installation: true, WebhookId: id},
					)
					return err
				},
				func() error {
					_, err := server.SendTestEvent(
						caller,
						&webhookv1.SendTestEventRequest{Installation: true, WebhookId: id},
					)
					return err
				},
				func() error {
					_, err := server.RedeliverWebhookDelivery(
						caller,
						&webhookv1.RedeliverWebhookDeliveryRequest{
							Installation: true,
							WebhookId:    id,
							DeliveryId:   uuid.NewString(),
						},
					)
					return err
				},
			}
			for i, call := range calls {
				if err := call(); codeOf(err) != connect.CodePermissionDenied {
					t.Errorf("call %d = %v, want PermissionDenied", i, err)
				}
			}
		})
	}
}

func TestInstallWebhookLifecycle(t *testing.T) {
	const allAlerts = "All alerts"
	t.Parallel()
	a, admin := newSystemRoleAPI(t)
	ctx := scoped(t, a.queries, admin.id)
	provider := newTestKeyProvider(t, "k1")
	server := NewWebhookServer(a.pool, a.queries, provider, false, limits.Defaults())
	created, err := server.CreateWebhook(ctx, &webhookv1.CreateWebhookRequest{
		Installation: true,
		Name:         "Cluster alerts",
		Url:          "http://receiver.internal/events",
		EventTypes:   []string{events.ClusterRecovered},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, signErr := webhooksig.Sign(
		created.GetSecret(),
		created.GetWebhook().GetId(),
		time.Now(),
		nil,
	); signErr != nil {
		t.Fatal(signErr)
	}
	id := created.GetWebhook().GetId()
	stored, err := a.queries.GetWebhook(
		ctx,
		genDb.GetWebhookParams{ID: uuid.MustParse(id), Kind: genDb.WebhookKindInstall},
	)
	if err != nil {
		t.Fatal(err)
	}
	if stored.WorkspaceID != nil || string(stored.Secret) == created.GetSecret() {
		t.Fatal("installation secret or owner stored incorrectly")
	}
	opened, err := webhooks.OpenSecrets(
		ctx,
		provider,
		stored.ID,
		secretkeys.WrappedKey{Provider: stored.Provider, KeyID: stored.KekID, Bytes: stored.WrappedDek},
		stored.Secret,
	)
	if err != nil || len(opened) != 1 || opened[0] != created.GetSecret() {
		t.Fatalf("sealed secret did not round trip: %v", err)
	}
	if _, operationErr := server.CreateWebhook(
		ctx,
		&webhookv1.CreateWebhookRequest{Installation: true, Url: stored.Url},
	); codeOf(
		operationErr,
	) != connect.CodeAlreadyExists {
		t.Fatalf("duplicate URL = %v", operationErr)
	}
	if _, operationErr := server.ListWebhooks(
		ctx,
		&webhookv1.ListWebhooksRequest{Installation: true, WorkspaceId: uuid.NewString()},
	); codeOf(
		operationErr,
	) != connect.CodeInvalidArgument {
		t.Fatalf("ambiguous scope = %v", operationErr)
	}
	// A workspace webhook is invisible even to a system admin when targeting the installation.
	tenant := seedTenant(t, a.pool, a.queries, "workspace-owner@corp.test", "workspace-org")
	workspace, err := a.queries.CreateWebhook(
		ctx,
		genDb.CreateWebhookParams{
			ID:          uuid.New(),
			Kind:        genDb.WebhookKindWorkspace,
			WorkspaceID: new(tenant.workspace(t, "shared")),
			Url:         receiverURL,
			Provider:    stored.Provider,
			KekID:       stored.KekID,
			WrappedDek:  stored.WrappedDek,
			Secret:      stored.Secret,
			EventTypes:  []string{},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, crossErr := server.DeleteWebhook(
		ctx,
		&webhookv1.DeleteWebhookRequest{Installation: true, WebhookId: workspace.ID.String()},
	); codeOf(
		crossErr,
	) != connect.CodeNotFound {
		t.Fatalf("cross-scope delete = %v", crossErr)
	}
	updated, err := server.UpdateWebhook(
		ctx,
		&webhookv1.UpdateWebhookRequest{
			Installation: true,
			WebhookId:    id,
			Name:         allAlerts,
			Url:          installURL,
			EventTypes:   []string{events.AlertFiring},
		},
	)
	if err != nil || updated.GetWebhook().GetName() != allAlerts {
		t.Fatalf("update = %v (%v)", updated, err)
	}
	rotated, err := server.RotateWebhookSecret(
		ctx,
		&webhookv1.RotateWebhookSecretRequest{Installation: true, WebhookId: id, GracePeriodSeconds: 3600},
	)
	if err != nil {
		t.Fatal(err)
	}
	if rotated.GetSecret() == created.GetSecret() || rotated.GetWebhook().GetPreviousSecretExpiresAt() == nil {
		t.Fatal("rotation did not replace the secret with a grace period")
	}
	if _, operationErr := server.SendTestEvent(
		ctx,
		&webhookv1.SendTestEventRequest{Installation: true, WebhookId: id},
	); operationErr != nil {
		t.Fatal(operationErr)
	}
	deliveries, err := server.ListWebhookDeliveries(
		ctx,
		&webhookv1.ListWebhookDeliveriesRequest{Installation: true, WebhookId: id, IncludeTotalCount: true},
	)
	if err != nil || len(deliveries.GetDeliveries()) != 1 ||
		deliveries.GetDeliveries()[0].GetEventType() != audit.WebhookTest {
		t.Fatalf("test deliveries = %v (%v)", deliveries, err)
	}
	if _, operationErr := server.DeleteWebhook(
		ctx,
		&webhookv1.DeleteWebhookRequest{Installation: true, WebhookId: id},
	); operationErr != nil {
		t.Fatal(operationErr)
	}
	listed, err := server.ListWebhooks(ctx, &webhookv1.ListWebhooksRequest{Installation: true})
	if err != nil || len(listed.GetWebhooks()) != 0 {
		t.Fatalf("list after delete = %v (%v)", listed, err)
	}
	for _, record := range dbtest.AuditRecords(t, a.pool) {
		if strings.HasPrefix(record.Action, "webhook") && record.WorkspaceID != nil {
			t.Fatalf("installation action acquired workspace scope: %s", record.Action)
		}
	}
}
