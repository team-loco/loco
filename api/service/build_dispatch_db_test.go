package service

import (
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/buildsource"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
)

const (
	testImageDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	testCacheDigest = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

var errInjectedWrite = errors.New("injected write failure")

type sentMessages struct {
	msgs []*agentv1.SyncResponse
}

func (s *sentMessages) send(msg *agentv1.SyncResponse) error {
	if msg.GetKeepWorkspaces() == nil {
		s.msgs = append(s.msgs, msg)
	}
	return nil
}

func (s *sentMessages) take() []*agentv1.SyncResponse {
	out := s.msgs
	s.msgs = nil
	return out
}

func (f *buildFixture) dispatchSession() (*syncSession, *sentMessages) {
	serverConfig := testAgentConfig()
	server := NewAgentServer(f.pool, f.queries, nil, f.bucket, nil, testHeartbeatInterval, serverConfig)
	sent := &sentMessages{}
	return newSyncSession(server, f.clusterID, sent.send), sent
}

func (f *buildFixture) queued(t *testing.T) string {
	t.Helper()
	id := f.create(t, 10).GetBuildId()
	f.uploadFor(t, id, 10)
	if _, err := f.start(id); err != nil {
		t.Fatalf("start build: %v", err)
	}
	return id
}

func buildStatus(id string, phase agentv1.BuildPhase) *agentv1.BuildStatus {
	return &agentv1.BuildStatus{BuildId: id, Phase: phase}
}

func startedBuilds(msgs []*agentv1.SyncResponse) []*agentv1.StartBuild {
	var out []*agentv1.StartBuild
	for _, msg := range msgs {
		if start := msg.GetStartBuild(); start != nil {
			out = append(out, start)
		}
	}
	return out
}

func canceledBuilds(msgs []*agentv1.SyncResponse) []string {
	var out []string
	for _, msg := range msgs {
		if cancel := msg.GetCancelBuild(); cancel != nil {
			out = append(out, cancel.GetBuildId())
		}
	}
	return out
}

func sourceKeyFor(id string) string {
	parsed := uuid.MustParse(id)
	return buildsource.Key(parsed)
}

func TestQueuedBuildIsSentOnceWithAFreshSourceURLAndTheLastCache(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	session, sent := f.dispatchSession()

	previous := f.create(t, 10).GetBuildId()
	if _, err := f.pool.Exec(f.ctx, `
UPDATE builds SET status = 'succeeded', image_digest = $2, cache_digest = $3, finished_at = NOW()
WHERE id = $1`, previous, testImageDigest, testCacheDigest); err != nil {
		t.Fatalf("mark previous build succeeded: %v", err)
	}

	id := f.queued(t)
	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatalf("send pending: %v", err)
	}
	starts := startedBuilds(sent.take())
	if len(starts) != 1 {
		t.Fatalf("sent %d StartBuild messages, want 1", len(starts))
	}
	start := starts[0]
	build := f.get(t, id)
	key := sourceKeyFor(id)
	wantCache := build.GetImageRepository() + "@" + testCacheDigest
	switch {
	case start.GetBuildId() != id:
		t.Fatalf("build id = %q, want %q", start.GetBuildId(), id)
	case start.GetResourceId() != f.resourceID.String():
		t.Fatalf("resource id = %q, want %q", start.GetResourceId(), f.resourceID)
	case start.GetWorkspaceId() == "":
		t.Fatal("no workspace id")
	case start.GetOrganizationId() != f.organizationID(t):
		t.Fatalf("organization id = %q, want the workspace's %s", start.GetOrganizationId(), f.organizationID(t))
	case !strings.Contains(start.GetSourceUrl(), key):
		t.Fatalf("source url %q does not reference %q", start.GetSourceUrl(), key)
	case start.GetDockerfilePath() != testDockerfile:
		t.Fatalf("dockerfile path = %q", start.GetDockerfilePath())
	case start.GetContext() != build.GetContext():
		t.Fatalf("context = %q, want %q", start.GetContext(), build.GetContext())
	case start.GetImageRepository() != build.GetImageRepository():
		t.Fatalf("image repository = %q, want %q", start.GetImageRepository(), build.GetImageRepository())
	case start.GetCacheRef() != wantCache:
		t.Fatalf("cache ref = %q, want %q", start.GetCacheRef(), wantCache)
	}
	if ttl := f.bucket.GetTTL(key); ttl < time.Hour {
		t.Fatalf("source url valid for %v, want at least an hour", ttl)
	}

	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatalf("send pending: %v", err)
	}
	if msgs := sent.take(); len(msgs) != 0 {
		t.Fatalf("resent %v for a build already sent on this stream", msgs)
	}
}

func TestBuildStatusMovesTheBuildThroughItsPhases(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	session, sent := f.dispatchSession()
	id := f.queued(t)
	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatalf("send pending: %v", err)
	}
	sent.take()

	pending := buildStatus(id, agentv1.BuildPhase_BUILD_PHASE_PENDING)
	pending.Message = "waiting for a node"
	if err := session.handleBuildStatus(f.ctx, pending); err != nil {
		t.Fatalf("pending: %v", err)
	}
	build := f.get(t, id)
	wantStatus(t, build, buildv1.BuildStatus_BUILD_STATUS_QUEUED)
	if build.GetMessage() != "waiting for a node" {
		t.Fatalf("message = %q, want the pending message", build.GetMessage())
	}

	running := buildStatus(id, agentv1.BuildPhase_BUILD_PHASE_RUNNING)
	if err := session.handleBuildStatus(f.ctx, running); err != nil {
		t.Fatalf("running: %v", err)
	}
	build = f.get(t, id)
	wantStatus(t, build, buildv1.BuildStatus_BUILD_STATUS_RUNNING)
	if build.GetStartedAt() == nil {
		t.Fatal("running build has no started_at")
	}

	otherClusterConfig := testAgentConfig()
	otherCluster := NewAgentServer(f.pool, f.queries, nil, f.bucket, nil, testHeartbeatInterval, otherClusterConfig)
	succeeded := buildStatus(id, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	succeeded.ImageDigest = testImageDigest
	succeeded.CacheDigest = testCacheDigest
	buildUUID := uuid.MustParse(id)
	if err := otherCluster.recordBuildStatus(f.ctx, f.otherCluster, 0, buildUUID, succeeded); err != nil {
		t.Fatalf("status from another cluster: %v", err)
	}
	wantStatus(t, f.get(t, id), buildv1.BuildStatus_BUILD_STATUS_RUNNING)

	if err := session.handleBuildStatus(f.ctx, succeeded); err != nil {
		t.Fatalf("succeeded: %v", err)
	}
	build = f.get(t, id)
	wantStatus(t, build, buildv1.BuildStatus_BUILD_STATUS_SUCCEEDED)
	if build.GetImageDigest() != testImageDigest || build.GetFinishedAt() == nil {
		t.Fatalf("succeeded build digest %q finished %v", build.GetImageDigest(), build.GetFinishedAt())
	}
	var cacheDigest *string
	row := f.pool.QueryRow(f.ctx, `SELECT cache_digest FROM builds WHERE id = $1`, id)
	if err := row.Scan(&cacheDigest); err != nil {
		t.Fatalf("read cache digest: %v", err)
	}
	if cacheDigest == nil || *cacheDigest != testCacheDigest {
		t.Fatalf("cache digest = %v, want %s", cacheDigest, testCacheDigest)
	}
	if f.bucket.DeleteCount(sourceKeyFor(id)) == 0 || !f.sourceDeleted(t, id) {
		t.Fatal("source not deleted after the build finished")
	}

	failed := buildStatus(id, agentv1.BuildPhase_BUILD_PHASE_FAILED)
	if err := session.handleBuildStatus(f.ctx, failed); err != nil {
		t.Fatalf("late failure: %v", err)
	}
	wantStatus(t, f.get(t, id), buildv1.BuildStatus_BUILD_STATUS_SUCCEEDED)
	if err := session.handleBuildStatus(f.ctx, succeeded); err != nil {
		t.Fatalf("replayed success: %v", err)
	}
	f.wantBuildOutcome(t, id, events.BuildSucceeded, genDb.ProducerTypeBuilder, "",
		map[string]any{events.FieldImageDigest: testImageDigest})
	if msgs := sent.take(); len(msgs) != 0 {
		t.Fatalf("sent %v in response to statuses of a build the cluster finished", msgs)
	}
}

func TestBuildKeepsTheStartCommandItDetected(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	session, _ := f.dispatchSession()
	for name, detected := range map[string]*string{
		"detected":      new("npm start && echo done"),
		"none detected": new(""),
		"not reported":  nil,
	} {
		id := f.queued(t)
		succeeded := buildStatus(id, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
		succeeded.ImageDigest = testImageDigest
		succeeded.StartCommand = detected
		if err := session.handleBuildStatus(f.ctx, succeeded); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		build := f.get(t, id)
		wantStatus(t, build, buildv1.BuildStatus_BUILD_STATUS_SUCCEEDED)
		if (build.StartCommand == nil) != (detected == nil) || build.GetStartCommand() != succeeded.GetStartCommand() {
			t.Errorf("%s: start command = %v, want %v", name, build.StartCommand, detected)
		}
	}
}

func TestSucceededWithoutADigestFailsTheBuild(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	session, _ := f.dispatchSession()
	id := f.queued(t)

	if err := session.handleBuildStatus(f.ctx, buildStatus(id, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)); err != nil {
		t.Fatalf("succeeded: %v", err)
	}
	build := f.get(t, id)
	wantStatus(t, build, buildv1.BuildStatus_BUILD_STATUS_FAILED)
	if build.GetMessage() != buildMissingDigestMessage {
		t.Fatalf("message = %q", build.GetMessage())
	}
	f.wantBuildOutcome(t, id, events.BuildFailed, genDb.ProducerTypeBuilder, buildMissingDigestMessage, nil)
}

func TestFailedAndCanceledStatusesRecordTheMessage(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	session, _ := f.dispatchSession()

	failedID := f.queued(t)
	failed := buildStatus(failedID, agentv1.BuildPhase_BUILD_PHASE_FAILED)
	failed.Message = "build exited with 1"
	if err := session.handleBuildStatus(f.ctx, failed); err != nil {
		t.Fatalf("failed: %v", err)
	}
	build := f.get(t, failedID)
	wantStatus(t, build, buildv1.BuildStatus_BUILD_STATUS_FAILED)
	if build.GetMessage() != "build exited with 1" || build.GetFinishedAt() == nil {
		t.Fatalf("failed build message %q finished %v", build.GetMessage(), build.GetFinishedAt())
	}

	if err := session.handleBuildStatus(f.ctx, failed); err != nil {
		t.Fatalf("replayed failure: %v", err)
	}
	f.wantBuildOutcome(
		t, failedID, events.BuildFailed, genDb.ProducerTypeBuilder, buildFailedMessage+" build exited with 1", nil,
	)

	canceledID := f.queued(t)
	canceled := buildStatus(canceledID, agentv1.BuildPhase_BUILD_PHASE_CANCELED)
	if err := session.handleBuildStatus(f.ctx, canceled); err != nil {
		t.Fatalf("canceled: %v", err)
	}
	wantStatus(t, f.get(t, canceledID), buildv1.BuildStatus_BUILD_STATUS_CANCELED)
}

func TestADelayedBuildReportKeepsWhenTheBuildFinished(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	session, _ := f.dispatchSession()
	id := f.queued(t)
	var finished time.Time
	if err := f.pool.QueryRow(t.Context(), "SELECT NOW() - INTERVAL '1 hour'").Scan(&finished); err != nil {
		t.Fatal(err)
	}
	failed := buildStatus(id, agentv1.BuildPhase_BUILD_PHASE_FAILED)
	failed.FinishedAt = timestamppb.New(finished)
	if err := session.handleBuildStatus(f.ctx, failed); err != nil {
		t.Fatalf("failed: %v", err)
	}
	var occurred, recorded time.Time
	if err := f.pool.QueryRow(
		t.Context(), "SELECT occurred_at, recorded_at FROM events WHERE subject_id = $1 AND type = $2",
		id, events.BuildFailed,
	).Scan(&occurred, &recorded); err != nil {
		t.Fatal(err)
	}
	if !occurred.Equal(finished) {
		t.Fatalf("occurred_at = %s, want when the build finished %s", occurred, finished)
	}
	if recorded.Sub(finished) < time.Hour {
		t.Fatalf("recorded_at = %s, want when the API stored the late report", recorded)
	}
}

func TestInvalidBuildStatusIsIgnored(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	session, _ := f.dispatchSession()
	id := f.queued(t)

	bad := buildStatus(id, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	bad.ImageDigest = "latest"
	if err := session.handleBuildStatus(f.ctx, bad); err != nil {
		t.Fatalf("status: %v", err)
	}
	wantStatus(t, f.get(t, id), buildv1.BuildStatus_BUILD_STATUS_QUEUED)
}

func TestCancelingASentBuildCancelsItOnTheCluster(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	session, sent := f.dispatchSession()
	id := f.queued(t)
	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatalf("send pending: %v", err)
	}
	sent.take()
	if err := session.reconcileInventory(f.ctx, &agentv1.Inventory{}); err != nil {
		t.Fatal(err)
	}

	if _, err := f.cancel(id); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if f.bucket.DeleteCount(sourceKeyFor(id)) == 0 || !f.sourceDeleted(t, id) {
		t.Fatal("source not deleted after the build was canceled")
	}
	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatalf("send pending: %v", err)
	}
	if got := canceledBuilds(sent.take()); len(got) != 1 || got[0] != id {
		t.Fatalf("canceled %v, want %s", got, id)
	}

	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatalf("send pending: %v", err)
	}
	if msgs := sent.take(); len(msgs) != 0 {
		t.Fatalf("resent %v after the cancel", msgs)
	}

	running := buildStatus(id, agentv1.BuildPhase_BUILD_PHASE_RUNNING)
	if err := session.handleBuildStatus(f.ctx, running); err != nil {
		t.Fatalf("running: %v", err)
	}
	wantStatus(t, f.get(t, id), buildv1.BuildStatus_BUILD_STATUS_CANCELED)
}

func TestInventoryBeforeStartPreservesASentCancel(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	session, sent := f.dispatchSession()
	inventory := &agentv1.Inventory{}
	id := f.queued(t)
	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatal(err)
	}
	sent.take()
	if _, err := f.cancel(id); err != nil {
		t.Fatal(err)
	}
	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatal(err)
	}
	if got := canceledBuilds(sent.take()); len(got) != 1 || got[0] != id {
		t.Fatalf("canceled %v, want %s", got, id)
	}
	if err := session.reconcileInventory(f.ctx, inventory); err != nil {
		t.Fatal(err)
	}
	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatal(err)
	}
	cancels := canceledBuilds(sent.take())
	t.Logf("inventory taken before start, received after cancel: repeated cancels=%d", len(cancels))
	if len(cancels) != 0 {
		t.Fatalf("resent cancels %v after the older inventory", cancels)
	}
}

func TestASupersededBuildIsCanceledAndItsReplacementStarted(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	session, sent := f.dispatchSession()
	first := f.queued(t)
	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatalf("send pending: %v", err)
	}
	sent.take()

	second := f.queued(t)
	if f.bucket.DeleteCount(sourceKeyFor(first)) == 0 || !f.sourceDeleted(t, first) {
		t.Fatal("superseded source not deleted")
	}
	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatalf("send pending: %v", err)
	}
	msgs := sent.take()
	starts := startedBuilds(msgs)
	cancels := canceledBuilds(msgs)
	if len(starts) != 1 || starts[0].GetBuildId() != second {
		t.Fatalf("started %v, want %s", starts, second)
	}
	if len(cancels) != 1 || cancels[0] != first {
		t.Fatalf("canceled %v, want %s", cancels, first)
	}
}

func TestABuildCanceledBeforeItsStartSettlesIsNotSent(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	sent := &sentMessages{}
	session := newSyncSession(f.tokenModeServer(f.queries), f.clusterID, sent.send)
	id := f.queued(t)
	if err := session.startQueuedBuilds(f.ctx); err != nil {
		t.Fatalf("start queued builds: %v", err)
	}
	apply := <-session.reports
	apply(f.ctx)
	if n := f.buildCredentialCount(t, id); n != 1 {
		t.Fatalf("%d registry credentials before the cancel, want 1", n)
	}
	if _, err := f.cancel(id); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if err := session.settle(f.ctx); err != nil {
		t.Fatalf("settle: %v", err)
	}
	if starts := startedBuilds(sent.take()); len(starts) != 0 {
		t.Fatalf("started %v after it was canceled", starts)
	}
}

func TestABuildQueuedWhileAStartIsQueuedIsSentWhenTheStartSettles(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	session, sent := f.dispatchSession()
	if err := session.startQueuedBuilds(f.ctx); err != nil {
		t.Fatalf("start queued builds: %v", err)
	}
	apply := <-session.reports
	apply(f.ctx)

	id := f.queued(t)
	if err := session.startQueuedBuilds(f.ctx); err != nil {
		t.Fatalf("start queued builds: %v", err)
	}
	if err := applyQueuedReports(f.ctx, session); err != nil {
		t.Fatalf("apply reports: %v", err)
	}
	if starts := startedBuilds(sent.take()); len(starts) != 1 || starts[0].GetBuildId() != id {
		t.Fatalf("started %v, want %s once", starts, id)
	}
	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatalf("send pending: %v", err)
	}
	if starts := startedBuilds(sent.take()); len(starts) != 0 {
		t.Fatalf("resent %v", starts)
	}
}

func TestASentBuildIsCanceledWhenItsClusterStopsRunningBuilds(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	session, sent := f.dispatchSession()
	id := f.queued(t)
	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatalf("send pending: %v", err)
	}
	sent.take()

	if _, err := f.pool.Exec(f.ctx, `UPDATE clusters SET role = 'apps' WHERE id = $1`, f.clusterID); err != nil {
		t.Fatal(err)
	}
	if err := session.sendPending(f.ctx); err != nil {
		t.Fatalf("send pending: %v", err)
	}
	if err := applyQueuedReports(f.ctx, session); err != nil {
		t.Fatalf("apply reports: %v", err)
	}
	wantStatus(t, f.get(t, id), buildv1.BuildStatus_BUILD_STATUS_FAILED)
	if got := canceledBuilds(sent.take()); len(got) != 1 || got[0] != id {
		t.Fatalf("canceled %v, want %s", got, id)
	}
}

func TestStatusForABuildTheControlPlaneCanceledCancelsIt(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	session, sent := f.dispatchSession()
	id := f.queued(t)
	if _, err := f.cancel(id); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	running := buildStatus(id, agentv1.BuildPhase_BUILD_PHASE_RUNNING)
	if err := session.handleBuildStatus(f.ctx, running); err != nil {
		t.Fatalf("running: %v", err)
	}
	if got := canceledBuilds(sent.take()); len(got) != 1 || got[0] != id {
		t.Fatalf("canceled %v, want %s", got, id)
	}
}

func (f *buildFixture) insertBuild(t *testing.T, status genDb.BuildStatus) string {
	t.Helper()
	resourceID := f.otherResource(t, "other-"+uuid.NewString()[:8])
	id := uuid.Must(uuid.NewV7())
	key := buildsource.Key(id)
	var digest *string
	if status == genDb.BuildStatusSucceeded {
		value := testImageDigest
		digest = &value
	}
	if _, err := f.pool.Exec(f.ctx, `
INSERT INTO builds (platform, id, resource_id, cluster_id, status, source_type, source_key, source_size,
                    dockerfile_path, image_repository, image_digest, requested_by_audit_id)
VALUES ('linux/amd64', $1, $2, $3, $4, 'upload', $5, 10, 'Dockerfile', 'registry.loco.test/x', $6, $7)`,
		id, resourceID, f.clusterID, status, key, digest, f.requestedBy,
	); err != nil {
		t.Fatalf("insert build: %v", err)
	}
	return id.String()
}

func (f *buildFixture) row(t *testing.T, id string) genDb.Build {
	t.Helper()
	parsed := uuid.MustParse(id)
	build, err := f.queries.GetBuildByID(f.ctx, parsed)
	if err != nil {
		t.Fatalf("get build %s: %v", id, err)
	}
	return build
}

func TestInventoryInFlightPreservesASentBuild(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	sent := &sentMessages{}
	session := newSyncSession(f.tokenModeServer(f.queries), f.clusterID, sent.send)
	id := f.queued(t)
	settle, err := session.applyInventoryChunk(f.ctx, &agentv1.Inventory{Complete: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatal(err)
	}
	first := startedBuilds(sent.take())
	if len(first) != 1 || first[0].GetBuildId() != id {
		t.Fatalf("started %v, want %s once", first, id)
	}
	if err := settle(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err := applyQueuedReports(f.ctx, session); err != nil {
		t.Fatal(err)
	}
	starts := startedBuilds(sent.take())
	credentials := f.buildCredentialCount(t, id)
	t.Logf("inventory taken before send: repeated starts=%d, registry credentials=%d", len(starts), credentials)
	if len(starts) != 0 || credentials != 1 {
		t.Fatal("want no repeated start and one registry credential")
	}
	if err := session.reconcileInventory(f.ctx, &agentv1.Inventory{}); err != nil {
		t.Fatal(err)
	}
	starts = startedBuilds(sent.take())
	if len(starts) != 0 {
		t.Fatalf("resent %v for an inventory received after the send but taken before it", starts)
	}
	if err := session.reconcileInventory(f.ctx, &agentv1.Inventory{
		BuildStartSequence: first[0].GetSequence(),
	}); err != nil {
		t.Fatal(err)
	}
	starts = startedBuilds(sent.take())
	if len(starts) != 1 || starts[0].GetBuildId() != id {
		t.Fatalf("started %v, want the missing build", starts)
	}
	if starts[0].GetSequence() <= first[0].GetSequence() {
		t.Fatal("resent build needs a later sequence")
	}
	t.Logf(
		"inventory taken after send: repeated starts=%d, registry credentials=%d",
		len(starts),
		f.buildCredentialCount(t, id),
	)
}

func TestInventoryRecoversBuildsAfterAReconnect(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	session, sent := f.dispatchSession()

	lost := f.insertBuild(t, genDb.BuildStatusRunning)
	queued := f.insertBuild(t, genDb.BuildStatusQueued)
	finished := f.insertBuild(t, genDb.BuildStatusSucceeded)
	canceled := f.insertBuild(t, genDb.BuildStatusCanceled)
	unknown := uuid.NewString()

	inventory := &agentv1.Inventory{Builds: []*agentv1.InventoryBuild{
		{BuildId: finished, Phase: agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED},
		{BuildId: canceled, Phase: agentv1.BuildPhase_BUILD_PHASE_RUNNING},
		{BuildId: unknown, Phase: agentv1.BuildPhase_BUILD_PHASE_PENDING},
	}}
	if err := session.reconcileInventory(f.ctx, inventory); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	lostBuild := f.row(t, lost)
	if lostBuild.Status != genDb.BuildStatusFailed || lostBuild.Message != buildMissingMessage ||
		lostBuild.FinishedAt == nil {
		t.Fatalf("lost build %s message %q finished %v", lostBuild.Status, lostBuild.Message, lostBuild.FinishedAt)
	}
	if f.bucket.DeleteCount(sourceKeyFor(lost)) == 0 || !f.sourceDeleted(t, lost) {
		t.Fatal("lost build source not deleted")
	}
	if status := f.row(t, finished).Status; status != genDb.BuildStatusSucceeded {
		t.Fatalf("finished build status = %s, want succeeded", status)
	}

	msgs := sent.take()
	starts := startedBuilds(msgs)
	if len(starts) != 1 || starts[0].GetBuildId() != queued {
		t.Fatalf("started %v, want the queued build %s", starts, queued)
	}
	cancels := canceledBuilds(msgs)
	wantCancels := map[string]bool{canceled: true, unknown: true}
	if len(cancels) != len(wantCancels) || !wantCancels[cancels[0]] || !wantCancels[cancels[1]] {
		t.Fatalf("canceled %v, want %s and %s", cancels, canceled, unknown)
	}

	held := &agentv1.Inventory{Builds: []*agentv1.InventoryBuild{
		{BuildId: queued, Phase: agentv1.BuildPhase_BUILD_PHASE_PENDING},
	}}
	if err := session.reconcileInventory(f.ctx, held); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if msgs := sent.take(); len(msgs) != 0 {
		t.Fatalf("sent %v for a queued build the cluster holds", msgs)
	}
	if status := f.row(t, queued).Status; status != genDb.BuildStatusQueued {
		t.Fatalf("queued build status = %s, want queued", status)
	}

	if err := session.reconcileInventory(
		f.ctx,
		&agentv1.Inventory{BuildStartSequence: starts[0].GetSequence()},
	); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	if starts := startedBuilds(sent.take()); len(starts) != 1 || starts[0].GetBuildId() != queued {
		t.Fatalf("started %v, want the queued build resent once the cluster lost it", starts)
	}
	f.wantBuildOutcome(t, lost, events.BuildFailed, genDb.ProducerTypeApi, buildMissingMessage, nil)
}

func TestSyncStreamDeliversQueuedAndCanceledBuilds(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	client := startSyncServerWithSources(t, f.deployFixture, f.bucket)
	ctx := t.Context()

	results := openSync(ctx, t, client, f.clusterID)
	select {
	case r := <-results:
		t.Fatalf("unexpected message before any build: %v", r)
	case <-time.After(300 * time.Millisecond):
	}

	id := f.queued(t)
	got := nextResult(t, results)
	if got.err != nil || got.msg.GetStartBuild().GetBuildId() != id {
		t.Fatalf("got %v, %v; want StartBuild for %s", got.msg, got.err, id)
	}

	if _, err := f.cancel(id); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	got = nextResult(t, results)
	if got.err != nil || got.msg.GetCancelBuild().GetBuildId() != id {
		t.Fatalf("got %v, %v; want CancelBuild for %s", got.msg, got.err, id)
	}
}

func TestBuildDispatchWithoutASourceBucketSendsNothing(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	f.queued(t)
	serverConfig := testAgentConfig()
	server := NewAgentServer(f.pool, f.queries, nil, nil, nil, testHeartbeatInterval, serverConfig)
	sent := &sentMessages{}
	session := newSyncSession(server, f.clusterID, sent.send)
	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatalf("send pending: %v", err)
	}
	if msgs := sent.take(); len(msgs) != 0 {
		t.Fatalf("sent %v without a source bucket", msgs)
	}
	n := f.count(t, `SELECT count(*) FROM builds WHERE resource_id = $1 AND status = 'queued'`)
	if n != 1 {
		t.Fatalf("%d queued builds, want 1", n)
	}
}

func TestTerminalStatusSurvivesAFailedWrite(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	session, sent := f.dispatchSession()
	id := f.queued(t)
	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatalf("send pending: %v", err)
	}
	running := buildStatus(id, agentv1.BuildPhase_BUILD_PHASE_RUNNING)
	if err := session.handleBuildStatus(f.ctx, running); err != nil {
		t.Fatalf("running: %v", err)
	}

	succeeded := buildStatus(id, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	succeeded.ImageDigest = testImageDigest
	if _, err := f.pool.Exec(f.ctx, failEventInsertsSQL); err != nil {
		t.Fatalf("install failing trigger: %v", err)
	}
	if err := session.handleBuildStatus(
		f.ctx,
		succeeded,
	); err == nil ||
		!strings.Contains(err.Error(), "event store unavailable") {
		t.Fatalf("handleBuildStatus with a failed event write = %v, want the write error so the stream re-syncs", err)
	}
	wantStatus(t, f.get(t, id), buildv1.BuildStatus_BUILD_STATUS_RUNNING)
	if _, held := session.builds.active[uuid.MustParse(id)]; !held {
		t.Fatal("the build left the active set before its terminal status was stored")
	}

	if f.bucket.DeleteCount(sourceKeyFor(id)) > 0 {
		t.Fatal("source deleted before the build outcome committed")
	}
	if _, err := f.pool.Exec(
		f.ctx,
		"DROP TRIGGER fail_event_insert ON events; DROP TRIGGER fail_audit_insert ON audit_log",
	); err != nil {
		t.Fatalf("drop failing trigger: %v", err)
	}
	resynced := newSyncSession(session.server, f.clusterID, sent.send)
	inventory := &agentv1.Inventory{
		Builds: []*agentv1.InventoryBuild{{BuildId: id, Phase: agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED}},
	}
	if err := resynced.reconcileInventory(f.ctx, inventory); err != nil {
		t.Fatalf("reconcile inventory: %v", err)
	}
	if err := resynced.handleBuildStatus(f.ctx, succeeded); err != nil {
		t.Fatalf("replayed status: %v", err)
	}
	build := f.get(t, id)
	wantStatus(t, build, buildv1.BuildStatus_BUILD_STATUS_SUCCEEDED)
	if build.GetImageDigest() != testImageDigest {
		t.Fatalf("image digest = %q, want %q", build.GetImageDigest(), testImageDigest)
	}
	f.wantBuildOutcome(t, id, events.BuildSucceeded, genDb.ProducerTypeBuilder, "",
		map[string]any{events.FieldImageDigest: testImageDigest})
}

func TestABuildFinishingOnTheWorkerIsNotCanceled(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	session, sent := f.dispatchSession()
	id := f.queued(t)
	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatalf("send pending: %v", err)
	}
	if err := session.handleBuildStatus(f.ctx, buildStatus(id, agentv1.BuildPhase_BUILD_PHASE_RUNNING)); err != nil {
		t.Fatalf("running: %v", err)
	}
	sent.take()

	succeeded := buildStatus(id, agentv1.BuildPhase_BUILD_PHASE_SUCCEEDED)
	succeeded.ImageDigest = testImageDigest
	msg := &agentv1.SyncRequest{Message: &agentv1.SyncRequest_BuildStatus{BuildStatus: succeeded}}
	if err := session.handle(f.ctx, msg); err != nil {
		t.Fatalf("queue succeeded: %v", err)
	}
	apply := <-session.reports
	apply(f.ctx)
	wantStatus(t, f.get(t, id), buildv1.BuildStatus_BUILD_STATUS_SUCCEEDED)

	if err := session.sendPending(f.ctx); err != nil {
		t.Fatalf("send pending before the report settled: %v", err)
	}
	if canceled := canceledBuilds(sent.take()); len(canceled) != 0 {
		t.Fatalf("canceled %v whose finish had not settled yet", canceled)
	}
	if err := session.settle(f.ctx); err != nil {
		t.Fatalf("settle: %v", err)
	}
	if canceled := canceledBuilds(sent.take()); len(canceled) != 0 {
		t.Fatalf("canceled %v after its finish settled", canceled)
	}
}

func TestABuildThatStartsFinishingWhileCancelsAreCheckedIsNotCanceled(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	session, sent := f.dispatchSession()
	id := f.queued(t)
	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatalf("send pending: %v", err)
	}
	if err := session.handleBuildStatus(f.ctx, buildStatus(id, agentv1.BuildPhase_BUILD_PHASE_RUNNING)); err != nil {
		t.Fatalf("running: %v", err)
	}
	sent.take()

	gate, err := f.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := gate.Rollback(f.ctx); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("release builds: %v", err)
		}
	})
	if _, err := gate.Exec(f.ctx, `LOCK TABLE builds IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	checked := make(chan error, 1)
	go func() { checked <- session.cancelStaleBuilds(f.ctx) }()
	dbtest.WaitForLockWaiters(t, f.pool, 1)

	session.setFinishing(uuid.MustParse(id), true)
	if _, err := gate.Exec(f.ctx,
		`UPDATE builds SET status = 'succeeded', image_digest = $2, finished_at = now() WHERE id = $1`,
		id, testImageDigest); err != nil {
		t.Fatal(err)
	}
	if err := gate.Commit(f.ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-checked; err != nil {
		t.Fatalf("cancel stale builds: %v", err)
	}
	if canceled := canceledBuilds(sent.take()); len(canceled) != 0 {
		t.Fatalf("canceled %v, whose finish began after the check started", canceled)
	}
}
