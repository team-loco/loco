package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"

	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/purge"
	orgv1 "github.com/team-loco/loco/gen/go/loco/org/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
)

const testPurgeDelay = 20 * time.Minute

type queuedPurge struct {
	Args        purge.Args
	ScheduledAt time.Time
}

// mustPurgeQueue returns a queue that inserts purge jobs into pool's database.
func mustPurgeQueue(pool *pgxpool.Pool) *purge.Queue {
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{})
	if err != nil {
		panic(err)
	}
	return purge.NewQueue(client, testPurgeDelay)
}

// purgeServers is the fixture's org, workspace and resource servers with one purge queue.
func purgeServers(t *testing.T, f *orgDeleteFixture) (*OrgServer, *WorkspaceServer, *ResourceServer) {
	t.Helper()
	queue := mustPurgeQueue(f.pool)
	return NewOrgServer(f.pool, f.queries, InvitationConfig{}, limits.Defaults(), queue),
		NewWorkspaceServer(f.pool, f.queries, limits.Defaults(), queue),
		NewResourceServer(
			f.pool, f.queries, testServiceDefaults(), testClusterSilentAfter, limits.Defaults(), nil, queue,
		)
}

func queuedPurges(t *testing.T, pool *pgxpool.Pool) []queuedPurge {
	t.Helper()
	rows, err := pool.Query(t.Context(),
		"SELECT args, scheduled_at FROM river_job WHERE kind = $1 ORDER BY scheduled_at", purge.Args{}.Kind())
	if err != nil {
		t.Fatal(err)
	}
	purges, err := pgx.CollectRows(rows, pgx.RowToStructByPos[queuedPurge])
	if err != nil {
		t.Fatal(err)
	}
	return purges
}

// assertPurgesQueued checks that a delete between from and the call queued one purge of want to run
// at once and one to run testPurgeDelay later.
func assertPurgesQueued(t *testing.T, pool *pgxpool.Pool, want purge.Args, from time.Time) {
	t.Helper()
	purges := queuedPurges(t, pool)
	if len(purges) != 2 {
		t.Fatalf("queued purges = %+v, want 2", purges)
	}
	now := time.Now()
	for _, queued := range purges {
		if queued.Args != want {
			t.Errorf("queued purge of %+v, want %+v", queued.Args, want)
		}
	}
	if first := purges[0].ScheduledAt; first.After(now) {
		t.Errorf("first purge scheduled at %s, after the delete returned at %s", first, now)
	}
	second := purges[1].ScheduledAt
	if second.Before(from.Add(testPurgeDelay)) || second.After(now.Add(testPurgeDelay)) {
		t.Errorf("second purge scheduled at %s, want %s after the delete", second, testPurgeDelay)
	}
}

func TestDeleteResourceQueuesItsTelemetryPurges(t *testing.T) {
	t.Parallel()
	f := newOrgDeleteFixture(t)
	_, _, resources := purgeServers(t, f)
	resourceID, err := f.createResource(t)
	if err != nil {
		t.Fatal(err)
	}
	from := time.Now()
	if _, err = resources.DeleteResource(
		f.owner,
		&resourcev1.DeleteResourceRequest{ResourceId: resourceID},
	); err != nil {
		t.Fatal(err)
	}
	want := purge.Resource(uuid.MustParse(f.workspaceID), uuid.MustParse(resourceID))
	assertPurgesQueued(t, f.pool, want, from)
}

func TestDeleteWorkspaceQueuesItsTelemetryPurges(t *testing.T) {
	t.Parallel()
	f := newOrgDeleteFixture(t)
	_, workspaces, _ := purgeServers(t, f)
	if _, err := f.createResource(t); err != nil {
		t.Fatal(err)
	}
	from := time.Now()
	if _, err := workspaces.DeleteWorkspace(f.owner, &workspacev1.DeleteWorkspaceRequest{
		WorkspaceId: f.workspaceID, ConfirmDeleteApps: true,
	}); err != nil {
		t.Fatal(err)
	}
	assertPurgesQueued(t, f.pool, purge.Workspace(uuid.MustParse(f.workspaceID)), from)
}

func TestDeleteOrgQueuesItsTelemetryPurges(t *testing.T) {
	t.Parallel()
	f := newOrgDeleteFixture(t)
	orgs, _, _ := purgeServers(t, f)
	from := time.Now()
	if _, err := orgs.DeleteOrg(f.owner, &orgv1.DeleteOrgRequest{OrgId: f.orgID}); err != nil {
		t.Fatal(err)
	}
	assertPurgesQueued(t, f.pool, purge.Org(uuid.MustParse(f.orgID)), from)
}

func TestRefusedDeletesQueueNoTelemetryPurge(t *testing.T) {
	t.Parallel()
	f := newOrgDeleteFixture(t)
	orgs, workspaces, _ := purgeServers(t, f)
	if _, err := f.createResource(t); err != nil {
		t.Fatal(err)
	}
	if _, err := orgs.DeleteOrg(f.owner, &orgv1.DeleteOrgRequest{OrgId: f.orgID}); err == nil {
		t.Fatal("deleted an organization whose workspace has a resource")
	}
	if _, err := workspaces.DeleteWorkspace(f.owner, &workspacev1.DeleteWorkspaceRequest{
		WorkspaceId: f.workspaceID,
	}); err == nil {
		t.Fatal("deleted a workspace with a resource without confirmation")
	}
	if purges := queuedPurges(t, f.pool); len(purges) != 0 {
		t.Fatalf("queued purges = %+v, want none", purges)
	}
}

func TestApplyDeletingAServiceQueuesItsTelemetryPurges(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	file := seedOwnedAsLive(t, f)
	f.addResource(t, planOld, planPartial)
	old, found := f.resourceByName(t, planOld)
	if !found {
		t.Fatalf("no %s resource", planOld)
	}
	from := time.Now()
	if _, err := applyFile(t, f, file, applyOptions{confirmDestructive: true}, f.adminScopes(t)); err != nil {
		t.Fatal(err)
	}
	assertPurgesQueued(t, f.pool, purge.Resource(f.workspaceID(t), old.ID), from)
}
