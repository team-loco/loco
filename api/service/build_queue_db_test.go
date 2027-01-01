package service

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/buildsource"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
)

const waitsForOneBuild = "Waiting for another build to finish: the organization runs 1 build at once"

// uploaded records a build of the resource whose source is uploaded but which nobody started.
func (f *buildFixture) uploaded(t *testing.T, resourceID uuid.UUID) string {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	key := buildsource.Key(id)
	if _, err := f.pool.Exec(t.Context(), `
INSERT INTO builds (platform, id, resource_id, status, source_type, source_key, source_size, dockerfile_path,
                    image_repository, requested_by_audit_id)
VALUES ('linux/amd64', $1, $2, 'awaiting_upload', 'upload', $3, 10, 'Dockerfile', 'registry.loco.test/x', $4)`,
		id, resourceID, key, f.requestedBy,
	); err != nil {
		t.Fatalf("insert build: %v", err)
	}
	f.bucket.Upload(key, 10)
	return id.String()
}

func (f *buildFixture) queueBuildOf(t *testing.T, resourceID uuid.UUID) string {
	t.Helper()
	id := f.uploaded(t, resourceID)
	if err := f.server.queueUploadedBuild(f.ctx, f.pool, f.queries, f.bucket, f.row(t, id)); err != nil {
		t.Fatalf("queue build: %v", err)
	}
	return id
}

// queueOther queues a build of a new resource in the fixture's workspace.
func (f *buildFixture) queueOther(t *testing.T) string {
	t.Helper()
	return f.queueBuildOf(t, f.otherResource(t, "other-"+uuid.NewString()[:8]))
}

func (f *buildFixture) startWaiting(t *testing.T) {
	t.Helper()
	if err := NewWaitingBuildStarter(f.pool, f.server.config, f.server.counts).Run(t.Context()); err != nil {
		t.Fatalf("start waiting builds: %v", err)
	}
}

func (f *buildFixture) wantStarted(t *testing.T, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if build := f.row(t, id); build.ClusterID == nil || buildStatusFinished(build.Status) {
			t.Fatalf("build %s is %s on cluster %v (%q), want it started",
				id, build.Status, build.ClusterID, build.Message)
		}
	}
}

func (f *buildFixture) wantWaiting(t *testing.T, message string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		build := f.row(t, id)
		if build.Status != genDb.BuildStatusQueued || build.ClusterID != nil || build.Message != message {
			t.Fatalf("build %s is %s on cluster %v with message %q, want it waiting with %q",
				id, build.Status, build.ClusterID, build.Message, message)
		}
	}
}

func (f *buildFixture) report(t *testing.T, id string, phase agentv1.BuildPhase) {
	t.Helper()
	build := f.row(t, id)
	status := buildStatus(id, phase)
	status.ImageDigest = testImageDigest
	if err := f.agentServer().recordBuildStatus(t.Context(), *build.ClusterID, 0, build.ID, status); err != nil {
		t.Fatalf("report %s: %v", phase, err)
	}
}

func TestBuildsPastTheLimitWaitAndStartOldestFirst(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	f.setLimit(t, limits.ConcurrentBuildsPerOrg, 2)
	otherWorkspace := f.tenant.resource(t, f.tenant.workspace(t, "ws2"), "svc", &resourcev1.ServiceSpec{})

	first, second := f.queued(t), f.queueBuildOf(t, otherWorkspace)
	third, fourth := f.queueOther(t), f.queueOther(t)
	f.wantStarted(t, first, second)
	const waits = "Waiting for another build to finish: the organization runs 2 builds at once"
	f.wantWaiting(t, waits, third, fourth)

	f.startWaiting(t)
	f.wantWaiting(t, waits, third, fourth)

	f.report(t, second, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	f.startWaiting(t)
	f.wantStarted(t, first, third)
	f.wantWaiting(t, waits, fourth)
	if message := f.row(t, third).Message; message != buildQueuedMessage {
		t.Fatalf("started build message = %q, want %q", message, buildQueuedMessage)
	}
}

func TestEveryWayABuildEndsStartsTheNext(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*testing.T, *buildFixture, genDb.Build){
		"succeeded": func(t *testing.T, f *buildFixture, build genDb.Build) {
			t.Helper()
			f.report(t, build.ID.String(), agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
		},
		"failed": func(t *testing.T, f *buildFixture, build genDb.Build) {
			t.Helper()
			f.report(t, build.ID.String(), agentv1.BuildPhase_BUILD_PHASE_FAILED)
		},
		"canceled on its cluster": func(t *testing.T, f *buildFixture, build genDb.Build) {
			t.Helper()
			f.report(t, build.ID.String(), agentv1.BuildPhase_BUILD_PHASE_CANCELED)
		},
		"canceled by a user": func(t *testing.T, f *buildFixture, build genDb.Build) {
			t.Helper()
			if _, err := f.cancel(build.ID.String()); err != nil {
				t.Fatal(err)
			}
		},
		"lost by its cluster": func(t *testing.T, f *buildFixture, build genDb.Build) {
			t.Helper()
			if err := f.agentServer().failClusterBuilds(t.Context(), 0, genDb.FailClusterBuildsParams{
				ClusterID: build.ClusterID, PreviousStatus: build.Status, Held: []uuid.UUID{}, Message: buildMissingMessage,
			}); err != nil {
				t.Fatal(err)
			}
		},
		"resource deleted": func(t *testing.T, f *buildFixture, build genDb.Build) {
			t.Helper()
			if err := f.queries.DeleteResource(t.Context(), build.ResourceID); err != nil {
				t.Fatal(err)
			}
		},
		"cluster removed": func(t *testing.T, f *buildFixture, build genDb.Build) {
			t.Helper()
			for _, operation := range []clusterOperation{clusterPause, clusterRemove} {
				if _, err := manageCluster(systemAdminContext(t), f.pool, operation, *build.ClusterID, true); err != nil {
					t.Fatal(err)
				}
			}
		},
		"limit raised": func(t *testing.T, f *buildFixture, _ genDb.Build) {
			t.Helper()
			f.setLimit(t, limits.ConcurrentBuildsPerOrg, 2)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newBuildFixture(t)
			f.setLimit(t, limits.ConcurrentBuildsPerOrg, 1)
			started := f.queued(t)
			next, last := f.queueOther(t), f.queueOther(t)
			f.wantWaiting(t, waitsForOneBuild, next, last)

			end(t, f, f.row(t, started))
			f.startWaiting(t)
			f.wantStarted(t, next)
			if build := f.row(t, last); build.ClusterID != nil {
				t.Fatal("both waiting builds started, want one")
			}
		})
	}
}

func TestDeletingAWorkspaceStartsTheNextBuildOfAnother(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	f.setLimit(t, limits.ConcurrentBuildsPerOrg, 1)
	workspaceID := f.tenant.workspace(t, "ws2")
	f.queueBuildOf(t, f.tenant.resource(t, workspaceID, "svc", &resourcev1.ServiceSpec{}))
	waiting := f.queued(t)
	f.wantWaiting(t, waitsForOneBuild, waiting)

	server := NewWorkspaceServer(f.pool, f.queries, limits.Defaults(), nil)
	if _, err := server.DeleteWorkspace(f.tenant.owner(t), &workspacev1.DeleteWorkspaceRequest{
		WorkspaceId: workspaceID.String(), ConfirmDeleteApps: true,
	}); err != nil {
		t.Fatal(err)
	}
	f.startWaiting(t)
	f.wantStarted(t, waiting)
}

func TestQueueingAnOlderGitHubBuildYieldsToTheNewerOne(t *testing.T) {
	t.Parallel()
	f := newGitHubBuildFixture(t)
	f.saveSource(t, ".", nil)
	older, newer := f.createGitHubBuild(t), f.createGitHubBuild(t)

	err := f.worker.builds.queueUploadedBuild(f.ctx, f.pool, f.queries, f.bucket, f.row(t, older.GetId()))
	if !errors.Is(err, errBuildSuperseded) {
		t.Fatalf("queue the older build = %v, want superseded", err)
	}
	wantStatus(t, f.get(t, older.GetId()), buildv1.BuildStatus_BUILD_STATUS_CANCELED)
	wantStatus(t, f.get(t, newer.GetId()), buildv1.BuildStatus_BUILD_STATUS_AWAITING_UPLOAD)
}

func TestStartingAnOlderUploadYieldsToTheNewerBuild(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	older := f.create(t, 10).GetBuildId()
	newer := f.create(t, 10).GetBuildId()
	f.uploadFor(t, older, 10)
	f.uploadFor(t, newer, 10)
	want := "superseded by build " + newer

	// The second start finds the build already canceled.
	for range 2 {
		_, err := f.start(older)
		wantCode(t, err, connect.CodeFailedPrecondition)
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("start of the older build = %v, want %q", err, want)
		}
	}
	canceled := f.get(t, older)
	wantStatus(t, canceled, buildv1.BuildStatus_BUILD_STATUS_CANCELED)
	if canceled.GetMessage() != want {
		t.Fatalf("message = %q, want %q", canceled.GetMessage(), want)
	}
	if !f.sourceDeleted(t, older) {
		t.Fatal("the older build kept its source")
	}
	if started, err := f.start(newer); err != nil || started.GetStatus() != buildv1.BuildStatus_BUILD_STATUS_QUEUED {
		t.Fatalf("start of the newer build = %v, %v; want it queued", started, err)
	}
}

func TestANewerBuildDoesNotPassOlderWaitingBuilds(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	f.setLimit(t, limits.ConcurrentBuildsPerOrg, 1)
	superseded := f.queued(t)
	older := f.queueOther(t)

	newer := f.queued(t)
	wantStatus(t, f.get(t, superseded), buildv1.BuildStatus_BUILD_STATUS_CANCELED)
	f.wantWaiting(t, waitsForOneBuild, older, newer)
	f.startWaiting(t)
	f.wantStarted(t, older)
	f.wantWaiting(t, waitsForOneBuild, newer)
}

func TestConcurrentStartsKeepTheLimit(t *testing.T) {
	t.Parallel()
	const limit, queued = 3, 12
	f := newBuildFixture(t)
	f.setLimit(t, limits.ConcurrentBuildsPerOrg, limit)
	builds := make([]genDb.Build, queued)
	for i := range builds {
		builds[i] = f.row(t, f.uploaded(t, f.otherResource(t, "other-"+uuid.NewString()[:8])))
	}
	starter := NewWaitingBuildStarter(f.pool, f.server.config, f.server.counts)

	release := make(chan struct{})
	errs := make(chan error, 2*queued)
	var racing sync.WaitGroup
	for _, build := range builds {
		racing.Go(func() {
			<-release
			errs <- f.server.queueUploadedBuild(f.ctx, f.pool, f.queries, f.bucket, build)
		})
		racing.Go(func() {
			<-release
			errs <- starter.Run(t.Context())
		})
	}
	close(release)
	racing.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	started := 0
	for _, build := range builds {
		if f.row(t, build.ID.String()).ClusterID != nil {
			started++
		}
	}
	if started != limit {
		t.Fatalf("%d builds started, want %d", started, limit)
	}
}

func TestOneOrganizationDoesNotDelayAnother(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	f.setLimit(t, limits.ConcurrentBuildsPerOrg, 1)
	started := f.queued(t)
	stuck := f.queueOther(t)

	second := seedTenant(t, f.pool, f.queries, "second@example.com", "second")
	workspaceID := second.workspace(t, "ws")
	ids := []string{"a", "b", "c", "d", "e", "f"}
	for i, name := range ids {
		ids[i] = f.queueBuildOf(t, second.resource(t, workspaceID, name, &resourcev1.ServiceSpec{}))
	}
	f.wantStarted(t, ids[:5]...)
	f.wantWaiting(t, "Waiting for another build to finish: the organization runs 5 builds at once", ids[5])

	f.report(t, started, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	f.report(t, ids[0], agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	if _, err := f.pool.Exec(t.Context(), `
CREATE FUNCTION refuse_start() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE 'refused'; END $$;
CREATE TRIGGER refuse_start BEFORE UPDATE ON builds FOR EACH ROW WHEN (OLD.id = '`+stuck+`')
EXECUTE FUNCTION refuse_start()`); err != nil {
		t.Fatal(err)
	}
	f.startWaiting(t)
	f.wantStarted(t, ids[5])
}

func TestAReconnectedClusterGetsOnlyStartedBuilds(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	f.setLimit(t, limits.ConcurrentBuildsPerOrg, 1)
	started, waiting := f.queued(t), f.queueOther(t)
	for range 2 {
		session, sent := f.dispatchSession()
		if err := session.sendPendingNow(t.Context()); err != nil {
			t.Fatal(err)
		}
		starts := startedBuilds(sent.take())
		if len(starts) != 1 || starts[0].GetBuildId() != started {
			t.Fatalf("stream sent %v, want only build %s", starts, started)
		}
	}
	f.wantWaiting(t, waitsForOneBuild, waiting)
}

func TestLoweringTheLimitStopsNoBuild(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	first, second := f.queued(t), f.queueOther(t)
	f.setLimit(t, limits.ConcurrentBuildsPerOrg, 1)
	waiting := f.queueOther(t)
	f.report(t, first, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	f.startWaiting(t)
	f.wantStarted(t, second)
	f.wantWaiting(t, waitsForOneBuild, waiting)
}

func TestAWaitingBuildNamesTheChangedLimit(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	f.setLimit(t, limits.ConcurrentBuildsPerOrg, 2)
	f.queued(t)
	f.queueOther(t)
	waiting := f.queueOther(t)
	f.setLimit(t, limits.ConcurrentBuildsPerOrg, 1)
	f.startWaiting(t)
	f.wantWaiting(t, waitsForOneBuild, waiting)
}

func TestStartingABuildNamesTheCallerOnlyForItsOwnBuild(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	f.setLimit(t, limits.ConcurrentBuildsPerOrg, 1)
	own, waited := f.queued(t), f.queueOther(t)
	f.report(t, own, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	f.startWaiting(t)
	f.wantStarted(t, waited)

	producers := map[string]genDb.ProducerType{own: genDb.ProducerTypeApi, waited: genDb.ProducerTypeScheduler}
	for id, want := range producers {
		var producer genDb.ProducerType
		if err := f.pool.QueryRow(
			t.Context(), `SELECT producer_type FROM events WHERE type = 'build.started' AND subject_id = $1`, id,
		).Scan(&producer); err != nil {
			t.Fatal(err)
		}
		if producer != want {
			t.Errorf("build.started producer = %s, want %s", producer, want)
		}
		var requests int
		if err := f.pool.QueryRow(
			t.Context(), `SELECT COUNT(*) FROM audit_log WHERE action = 'build.start_requested' AND target_id = $1`, id,
		).Scan(&requests); err != nil {
			t.Fatal(err)
		}
		if requests != 1 {
			t.Errorf("%d start requests recorded for build %s, want 1", requests, id)
		}
	}
}

func TestABuildIsRefusedWhenNoClusterRunsItsPlatform(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	id := uuid.MustParse(f.uploaded(t, f.resourceID))
	if _, err := f.pool.Exec(t.Context(), `UPDATE builds SET platform = 'linux/arm64' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.server.queueBuild(f.ctx, f.pool, id, f.resourceID); !errors.Is(err, errNoBuildCluster) {
		t.Fatalf("queue build = %v, want %v", err, errNoBuildCluster)
	}
	if status := f.row(t, id.String()).Status; status != genDb.BuildStatusAwaitingUpload {
		t.Fatalf("refused build is %s, want it to await its start", status)
	}
}

func TestASilentClusterHoldsNoPlaceAndItsReturnStopsNoBuild(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	f.setLimit(t, limits.ConcurrentBuildsPerOrg, 1)
	held, next, last := f.queued(t), f.queueOther(t), f.queueOther(t)
	f.report(t, held, agentv1.BuildPhase_BUILD_PHASE_RUNNING)

	setHeartbeats(t, f.pool, time.Now().Add(-2*testClusterSilentAfter), clusterHealthHealthy, f.clusterID)
	f.startWaiting(t)
	if build := f.row(t, next); build.ClusterID == nil || *build.ClusterID != f.otherCluster {
		t.Fatalf("next build is on cluster %v, want the healthy cluster %s", build.ClusterID, f.otherCluster)
	}

	setHeartbeats(t, f.pool, time.Now(), clusterHealthHealthy, f.clusterID)
	f.startWaiting(t)
	f.wantStarted(t, held, next)
	f.wantWaiting(t, waitsForOneBuild, last)
}

func TestABuildWhosePlatformHasNoClusterHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	f.setLimit(t, limits.ConcurrentBuildsPerOrg, 1)
	started := f.queued(t)
	unbuildable, next := f.queueOther(t), f.queueOther(t)
	if _, err := f.pool.Exec(
		t.Context(), `UPDATE builds SET platform = 'linux/arm64' WHERE id = $1`, unbuildable,
	); err != nil {
		t.Fatal(err)
	}
	f.report(t, started, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	f.startWaiting(t)
	f.wantStarted(t, next)
	f.wantWaiting(t, buildNoClusterMessage, unbuildable)
}

func TestAWaitingBuildSaysWhenNoClusterIsLeft(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	f.setLimit(t, limits.ConcurrentBuildsPerOrg, 1)
	f.queued(t)
	waiting := f.queueOther(t)
	setHeartbeats(t, f.pool, time.Now().Add(-2*testClusterSilentAfter), clusterHealthHealthy)
	f.startWaiting(t)
	f.wantWaiting(t, buildNoClusterMessage, waiting)

	setHeartbeats(t, f.pool, time.Now(), clusterHealthHealthy, f.otherCluster)
	f.startWaiting(t)
	f.wantStarted(t, waiting)
}

func TestCancelingAWaitingBuildDeletesItsSource(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	f.setLimit(t, limits.ConcurrentBuildsPerOrg, 1)
	f.queueOther(t)
	waiting := f.queued(t)
	f.wantWaiting(t, waitsForOneBuild, waiting)
	canceled, err := f.cancel(waiting)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, canceled, buildv1.BuildStatus_BUILD_STATUS_CANCELED)
	if f.bucket.DeleteCount(sourceKeyFor(waiting)) == 0 || !f.sourceDeleted(t, waiting) {
		t.Fatal("the canceled build's source was not deleted")
	}
}
