package webhooks_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/team-loco/loco/api/db/dbtest"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/team-loco/loco/api/events"
	"github.com/team-loco/loco/api/pkg/secretkeys"
	"github.com/team-loco/loco/api/pkg/webhooksig"
	"github.com/team-loco/loco/api/webhooks"
)

const (
	installAll      = "https://all.install.test/events"
	installExtra    = "https://extra.install.test/events"
	installFiltered = "https://filtered.install.test/events"

	checkViolation             = "23514"
	webhookKindOwnerConstraint = "webhooks_kind_owner"
)

type installRow struct {
	id         uuid.UUID
	secret     string
	eventTypes []string
}

func (f *fixture) installRows(t *testing.T) map[string]installRow {
	t.Helper()
	rows, err := f.pool.Query(
		t.Context(),
		"SELECT id, url, provider, kek_id, wrapped_dek, secret, event_types FROM webhooks WHERE kind = 'install'",
	)
	if err != nil {
		t.Fatalf("install rows: %v", err)
	}
	defer rows.Close()
	out := map[string]installRow{}
	for rows.Next() {
		var url string
		var key secretkeys.WrappedKey
		var sealed []byte
		var row installRow
		if scanErr := rows.Scan(
			&row.id, &url, &key.Provider, &key.KeyID, &key.Bytes, &sealed, &row.eventTypes,
		); scanErr != nil {
			t.Fatalf("scan: %v", scanErr)
		}
		opened, openErr := webhooks.OpenSecrets(t.Context(), f.provider, row.id, key, sealed)
		if openErr != nil {
			t.Fatalf("open install webhook secret: %v", openErr)
		}
		assertSealed(t, sealed, opened[0])
		row.secret = opened[0]
		out[url] = row
	}
	if rows.Err() != nil {
		t.Fatalf("install rows: %v", rows.Err())
	}
	return out
}

func (f *fixture) sync(t *testing.T, hooks ...dbtest.Webhook) {
	t.Helper()
	if err := dbtest.SeedInstallWebhooks(t.Context(), f.pool, f.provider, hooks); err != nil {
		t.Fatalf("sync: %v", err)
	}
}

func newSecret(t *testing.T) string {
	t.Helper()
	secret, err := webhooksig.NewSecret()
	if err != nil {
		t.Fatalf("secret: %v", err)
	}
	return secret
}

func TestInstallWebhooksReceiveEveryEvent(t *testing.T) {
	f := newFixture(t)
	f.sync(
		t,
		dbtest.Webhook{URL: installAll, Secret: newSecret(t), EventTypes: []string{}},
		dbtest.Webhook{
			URL:        installFiltered,
			Secret:     newSecret(t),
			EventTypes: []string{events.ClusterRecovered},
		},
	)
	workspace, _ := f.webhook(t, f.workspaceID)

	f.record(t, f.workspaceID, events.BuildSucceeded)
	f.record(t, f.other, events.BuildCreated)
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

	installed := f.installRows(t)
	typesOf := func(id uuid.UUID) []string {
		rows := f.deliveries(t, id)
		out := make([]string, 0, len(rows))
		for _, d := range rows {
			out = append(out, d.EventType)
		}
		slices.Sort(out)
		return out
	}
	everything := []string{
		events.ClusterRecovered,
		events.BuildCreated,
		events.BuildStarted,
		events.BuildSucceeded,
	}
	slices.Sort(everything)
	if got := typesOf(installed[installAll].id); !slices.Equal(got, everything) {
		t.Fatalf("install-wide webhook got %v, want %v", got, everything)
	}
	if got := typesOf(installed[installFiltered].id); !slices.Equal(got, []string{events.ClusterRecovered}) {
		t.Fatalf("filtered install-wide webhook got %v", got)
	}
	if got := typesOf(workspace.ID); !slices.Equal(got, []string{events.BuildSucceeded}) {
		t.Fatalf("workspace webhook got %v", got)
	}
}

func TestInstallWebhooksBypassPrivateNetworkGuard(t *testing.T) {
	f := newFixture(t)
	secret := newSecret(t)
	r := newReceiver(t, secret)
	f.sync(t, dbtest.Webhook{URL: r.srv.URL, Secret: secret, EventTypes: []string{}})
	workspace, _ := f.webhook(t, f.workspaceID)
	f.setURL(t, workspace.ID, r.srv.URL)
	f.record(t, f.workspaceID, events.BuildFailed)

	if sent := f.deliverDue(t.Context(), t, f.worker(f.provider, false)); sent != 2 {
		t.Fatalf("sent %d deliveries, want 2", sent)
	}
	if got := r.types(); !slices.Equal(got, []string{events.BuildFailed}) {
		t.Fatalf("receiver got %v", got)
	}
	install := f.deliveries(t, f.installRows(t)[r.srv.URL].id)[0]
	if install.Status != webhooks.StatusSucceeded || install.LastError != nil {
		t.Fatalf("install-wide delivery = %+v", install)
	}
	refused := f.deliveries(t, workspace.ID)[0]
	if refused.Status != webhooks.StatusPending || refused.LastError == nil ||
		!strings.Contains(*refused.LastError, webhooks.ErrBlockedAddress.Error()) {
		t.Fatalf("workspace delivery to loopback = %+v", refused)
	}
}

func TestWebhookKindMatchesOwner(t *testing.T) {
	f := newFixture(t)
	_, sealed, err := webhooks.SealSecretWithNewKey(t.Context(), f.provider, uuid.New(), newSecret(t))
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	for name, tc := range map[string]struct {
		kind      string
		workspace *uuid.UUID
	}{
		"install with a workspace":    {kind: "install", workspace: &f.workspaceID},
		"workspace without workspace": {kind: "workspace"},
	} {
		_, err := f.pool.Exec(
			t.Context(),
			`INSERT INTO webhooks (kind, workspace_id, url, provider, kek_id, wrapped_dek, secret)
			VALUES ($1, $2, $3, 'transit', 'v1', $4, $4)`,
			tc.kind,
			tc.workspace,
			installExtra,
			sealed,
		)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != checkViolation ||
			pgErr.ConstraintName != webhookKindOwnerConstraint {
			t.Fatalf("%s: insert = %v", name, err)
		}
	}
}
