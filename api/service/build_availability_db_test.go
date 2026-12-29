package service

import (
	"errors"
	"strings"
	"testing"

	"connectrpc.com/connect/v2/connectinprocess"
	"connectrpc.com/connect/v2/connectproto"
	"github.com/team-loco/loco/gen/go/loco/agent/v1/agentv1connect"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/team-loco/loco/api/events"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/limits"
	agentv1 "github.com/team-loco/loco/gen/go/loco/agent/v1"
	buildv1 "github.com/team-loco/loco/gen/go/loco/build/v1"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
)

func (f *buildFixture) disableBuilds(t *testing.T, clusterID uuid.UUID) {
	t.Helper()
	if _, err := f.pool.Exec(
		f.ctx,
		`UPDATE clusters SET role = 'apps' WHERE id = $1`,
		clusterID,
	); err != nil {
		t.Fatalf("disable builds on %s: %v", clusterID, err)
	}
}

func wantBuildsUnavailable(t *testing.T, err error, wantMessage string) {
	t.Helper()
	wantCode(t, err, connect.CodeFailedPrecondition)
	connectErr, ok := errors.AsType[*connect.Error](err)
	if !ok {
		t.Fatalf("error %v is not a connect error", err)
	}
	if connectErr.Message() != wantMessage {
		t.Fatalf("message = %q, want %q", connectErr.Message(), wantMessage)
	}
	for _, detail := range connectErr.Details() {
		value, valueErr := connectproto.UnmarshalErrorDetail(detail)
		if valueErr != nil {
			continue
		}
		if _, isUnavailable := value.(*buildv1.BuildsUnavailable); isUnavailable {
			return
		}
	}
	t.Fatalf("error %v carries no BuildsUnavailable detail", err)
}

func TestStartBuildSkipsClustersWithoutBuilds(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	if _, err := f.pool.Exec(
		f.ctx,
		`UPDATE clusters SET created_at = NOW() - INTERVAL '2 hours' WHERE id = $1`,
		f.otherCluster,
	); err != nil {
		t.Fatalf("make the other cluster the oldest: %v", err)
	}
	f.disableBuilds(t, f.otherCluster)

	id := f.create(t, 10).GetBuildId()
	f.uploadFor(t, id, 10)
	build, err := f.start(id)
	if err != nil {
		t.Fatalf("start build: %v", err)
	}
	if got, want := build.GetClusterId(), f.clusterID.String(); got != want {
		t.Fatalf("build queued on %q, want %q, the oldest cluster that accepts builds", got, want)
	}

	id = f.create(t, 10).GetBuildId()
	f.uploadFor(t, id, 10)
	f.disableBuilds(t, f.clusterID)
	_, err = f.start(id)
	wantBuildsUnavailable(t, err, errNoBuildCluster.Error()+" for "+testPlatform)
	wantStatus(t, f.get(t, id), buildv1.BuildStatus_BUILD_STATUS_AWAITING_UPLOAD)
}

func TestCreateBuildFailsBeforeUploadWhenNoClusterAcceptsBuilds(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	f.disableBuilds(t, f.clusterID)
	f.disableBuilds(t, f.otherCluster)

	req := &buildv1.CreateBuildRequest{
		ResourceId:     f.resourceID.String(),
		DockerfilePath: new(testDockerfile),
		SourceSize:     10,
	}
	_, err := f.server.CreateBuild(f.ctx, req)
	wantBuildsUnavailable(t, err, errNoBuildCluster.Error()+" for "+testPlatform)
	if len(f.bucket.Presigned()) != 0 {
		t.Fatalf("presigned %d uploads for a build no cluster can run", len(f.bucket.Presigned()))
	}
}

func TestBuildServiceWithoutABucketIsUnavailable(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	server := NewBuildServer(f.pool, f.queries, nil, f.server.config, limits.Defaults(), GitHubBuilds{})
	req := &buildv1.CreateBuildRequest{
		ResourceId:     f.resourceID.String(),
		DockerfilePath: new(testDockerfile),
		SourceSize:     10,
	}
	_, err := server.CreateBuild(f.ctx, req)
	wantBuildsUnavailable(t, err, ErrBuildsNotEnabled.Error())
}

func TestBuildsQueuedOnAClusterThatDisabledBuildsFail(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	session, sent := f.dispatchSession()
	id := f.queued(t)
	f.disableBuilds(t, f.clusterID)

	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatalf("send pending: %v", err)
	}
	if starts := startedBuilds(sent.take()); len(starts) != 0 {
		t.Fatalf("sent %d StartBuild messages to a cluster without builds", len(starts))
	}
	build := f.get(t, id)
	wantStatus(t, build, buildv1.BuildStatus_BUILD_STATUS_FAILED)
	if build.GetMessage() != buildsDisabledMessage {
		t.Fatalf("message = %q, want %q", build.GetMessage(), buildsDisabledMessage)
	}
	if f.bucket.DeleteCount(sourceKeyFor(id)) == 0 {
		t.Fatal("the failed build's source was not deleted")
	}
	if err := session.sendPendingNow(f.ctx); err != nil {
		t.Fatalf("send pending again: %v", err)
	}
	f.wantBuildOutcome(t, id, events.BuildFailed, genDb.ProducerTypeApi, buildsDisabledMessage, nil)
}

func TestRegisterAndHeartbeatRecordTheClusterRoleAndObjectStore(t *testing.T) {
	t.Parallel()
	f := newBuildFixture(t)
	server := NewAgentServer(f.pool, f.queries, nil, f.bucket, nil, testHeartbeatInterval, testAgentConfig())
	rpcServer := connect.NewServer()
	agentv1connect.RegisterAgentServiceHandler(rpcServer, server)
	transport := connectinprocess.New(rpcServer)
	registerClient := agentv1connect.NewAgentServiceClient(connect.NewClient(transport))
	register := func(role clusterv1.ClusterRole, objectStore bool, hostname string) {
		t.Helper()
		req := &agentv1.RegisterRequest{
			AgentVersion:        "test",
			Region:              testRegion,
			Role:                role,
			ClusterKey:          f.clusterID.String(),
			ObjectStore:         objectStore,
			ObjectStoreHostname: hostname,
		}
		ctx := agentContext(f.ctx, t, f.clusterID)
		resp, err := registerClient.Register(ctx, req)
		if err != nil {
			t.Fatalf("register: %v", err)
		}
		if got := resp.GetHeartbeatInterval().AsDuration(); got != testHeartbeatInterval {
			t.Fatalf("heartbeat interval = %s, want %s", got, testHeartbeatInterval)
		}
	}
	role := func() genDb.ClusterRole {
		t.Helper()
		stored, err := f.queries.GetClusterRole(f.ctx, f.clusterID)
		if err != nil {
			t.Fatalf("read role: %v", err)
		}
		return stored
	}
	objectStore := func() bool {
		t.Helper()
		var stored bool
		if err := f.pool.QueryRow(f.ctx, `SELECT object_store FROM clusters WHERE id = $1`, f.clusterID).
			Scan(&stored); err != nil {
			t.Fatalf("read object store: %v", err)
		}
		return stored
	}

	storeHostname := func() string {
		t.Helper()
		var stored string
		if err := f.pool.QueryRow(f.ctx, `SELECT object_store_hostname FROM clusters WHERE id = $1`, f.clusterID).
			Scan(&stored); err != nil {
			t.Fatalf("read object store hostname: %v", err)
		}
		return stored
	}

	register(clusterv1.ClusterRole_CLUSTER_ROLE_APPS, true, testStoreHostname)
	if got := storeHostname(); got != testStoreHostname {
		t.Fatalf("object store hostname = %q after the agent registered with %s", got, testStoreHostname)
	}
	if got := role(); got != genDb.ClusterRoleApps || !objectStore() {
		t.Fatalf("role = %s, object store %t after the agent registered as apps with one", got, objectStore())
	}
	register(clusterv1.ClusterRole_CLUSTER_ROLE_BUILDS, false, "")
	if got := role(); got != genDb.ClusterRoleBuilds || objectStore() {
		t.Fatalf("role = %s, object store %t after the agent registered as builds without one", got, objectStore())
	}

	client := startSyncServerWithSources(t, f.deployFixture, f.bucket)
	ctx := agentContext(f.ctx, t, f.clusterID)
	stream, err := client.Sync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, heartbeat := range []*agentv1.Heartbeat{{}, {
		Role: clusterv1.ClusterRole_CLUSTER_ROLE_ALL, ObjectStore: true, ObjectStoreHostname: testStoreHostname,
	}} {
		message := &agentv1.SyncRequest{Message: &agentv1.SyncRequest_Heartbeat{Heartbeat: heartbeat}}
		if err := stream.Send(message); err != nil {
			t.Fatalf("send heartbeat: %v", err)
		}
	}
	waitFor(t, "role all and an object store with a hostname after a heartbeat reporting them", func() bool {
		return role() == genDb.ClusterRoleAll && objectStore() && storeHostname() == testStoreHostname
	})
}

func TestBuildSelectionRequiresHealthyRecentHeartbeats(t *testing.T) {
	t.Parallel()
	for name, invalid := range map[string]string{
		"stale":     "UPDATE cluster_heartbeats SET last_heartbeat = NOW() - INTERVAL '1 day' WHERE cluster_id = $1",
		"never":     "DELETE FROM cluster_heartbeats WHERE cluster_id = $1",
		"unhealthy": "UPDATE cluster_heartbeats SET health_status = 'unhealthy' WHERE cluster_id = $1",
		"degraded":  "UPDATE cluster_heartbeats SET health_status = 'degraded' WHERE cluster_id = $1",
	} {
		t.Run(name, func(t *testing.T) {
			f := newBuildFixture(t)
			invalidate := func(id uuid.UUID) {
				t.Helper()
				if _, err := f.pool.Exec(f.ctx, invalid, id); err != nil {
					t.Fatal(err)
				}
			}
			invalidate(f.clusterID)
			id := f.create(t, 10).GetBuildId()
			f.uploadFor(t, id, 10)
			build, err := f.start(id)
			if err != nil {
				t.Fatal(err)
			}
			if build.GetClusterId() != f.otherCluster.String() {
				t.Fatalf("queued on unavailable oldest builder: %v", build)
			}

			pending := f.create(t, 10).GetBuildId()
			f.uploadFor(t, pending, 10)
			invalidate(f.otherCluster)
			_, err = f.start(pending)
			wantBuildsUnavailable(t, err, errNoBuildCluster.Error()+" for "+testPlatform)
			wantStatus(t, f.get(t, pending), buildv1.BuildStatus_BUILD_STATUS_AWAITING_UPLOAD)
			if !strings.Contains(err.Error(), "healthy") || !strings.Contains(err.Error(), "heartbeat") {
				t.Fatal(err)
			}

			presigned := len(f.bucket.Presigned())
			_, err = f.server.CreateBuild(f.ctx, &buildv1.CreateBuildRequest{
				ResourceId: f.resourceID.String(), DockerfilePath: new(testDockerfile), SourceSize: 10,
			})
			wantBuildsUnavailable(t, err, errNoBuildCluster.Error()+" for "+testPlatform)
			if len(f.bucket.Presigned()) != presigned {
				t.Fatal("created an upload without a live builder")
			}
		})
	}
}
