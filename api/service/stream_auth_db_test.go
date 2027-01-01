package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/team-loco/loco/api/auth"
	"github.com/team-loco/loco/api/authz"
	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/interceptor"
	"github.com/team-loco/loco/api/limits"
	"github.com/team-loco/loco/api/pkg/pgnotify"
	"github.com/team-loco/loco/api/tvm"
	deploymentv1 "github.com/team-loco/loco/gen/go/loco/deployment/v1"
	"github.com/team-loco/loco/gen/go/loco/deployment/v1/deploymentv1connect"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/gen/go/loco/observability/v1/observabilityv1connect"
	tokenv1 "github.com/team-loco/loco/gen/go/loco/token/v1"
	"github.com/team-loco/loco/gen/go/loco/token/v1/tokenv1connect"
	"github.com/team-loco/loco/internal/bearer"
	"github.com/team-loco/loco/internal/rpc"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type streamCredential uint8

const (
	streamSession streamCredential = iota
	streamPersonal
	streamOwned
)

type streamChange uint8

const (
	streamDelete streamChange = iota
	streamSuspend
	streamExpireSession
	streamRemoveGrants
	streamRevoke
	streamExpireToken
	streamDatabaseUnavailable
)

func TestDeploymentWatchesObserveCredentialAndPermissionChanges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		credential streamCredential
		change     streamChange
		want       connect.Code
	}{
		{"session deleted", streamSession, streamDelete, connect.CodeUnauthenticated},
		{"session suspended", streamSession, streamSuspend, connect.CodeUnauthenticated},
		{"session expired", streamSession, streamExpireSession, connect.CodeUnauthenticated},
		{"session grant removed", streamSession, streamRemoveGrants, connect.CodeNotFound},
		{"personal deleted", streamPersonal, streamDelete, connect.CodeUnauthenticated},
		{"personal suspended", streamPersonal, streamSuspend, connect.CodeUnauthenticated},
		{"personal revoked", streamPersonal, streamRevoke, connect.CodeUnauthenticated},
		{"personal grant removed", streamPersonal, streamRemoveGrants, connect.CodeNotFound},
		{"owned revoked", streamOwned, streamRevoke, connect.CodeUnauthenticated},
		{"owned expired", streamOwned, streamExpireToken, connect.CodeUnauthenticated},
		{"database unavailable", streamSession, streamDatabaseUnavailable, connect.CodeInternal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The watch polls more often than it rechecks access.
			f := newWatchFixture(t, 250*time.Millisecond)
			token := f.issue(t, tc.credential)
			ctx, cancel := context.WithTimeout(t.Context(), streamWait)
			defer cancel()
			stream := f.open(ctx, t, streamHTTPClients(t, f.server(f.machine), token))
			var err error
			// The mutation uses a separate DB operation after opening the HTTP stream.
			switch tc.change {
			case streamDatabaseUnavailable:
				f.pool.Close()
			case streamDelete:
				err = f.queries.DeleteUser(t.Context(), f.userID)
			case streamSuspend:
				_, err = f.queries.SetUserStatus(t.Context(), genDb.SetUserStatusParams{
					ID: f.userID, Status: genDb.UserStatusSuspended,
				})
			case streamRemoveGrants:
				_, err = f.pool.Exec(t.Context(), "DELETE FROM user_scopes WHERE user_id = $1", f.userID)
			case streamRevoke:
				err = f.machine.Revoke(t.Context(), token)
			case streamExpireSession:
				_, err = f.pool.Exec(
					t.Context(),
					"UPDATE session_tokens SET access_expires_at = NOW() - interval '1 second' WHERE user_id = $1",
					f.userID,
				)
			case streamExpireToken:
				_, err = f.pool.Exec(
					t.Context(),
					"UPDATE api_tokens SET expires_at = NOW() - interval '1 second' WHERE token_hash = $1",
					bearer.Hash(token),
				)
			}
			if err != nil {
				t.Fatal(err)
			}
			// The change is in effect once its write returns; how long the write took is not the stream's.
			changed, before := time.Now(), f.pool.Stat()
			if _, err = stream.Receive(); connect.CodeOf(err) != tc.want {
				pool := f.pool.Stat()
				t.Fatalf(
					"idle stream after %s = %v, want %s; %s after the change, since then the pool made %d acquires "+
						"(%d cut off by a deadline), spent %s acquiring and %s waiting with no idle connection; "+
						"now %d of %d connections acquired, %d idle, %d being opened",
					tc.name,
					err,
					tc.want,
					time.Since(changed),
					pool.AcquireCount()-before.AcquireCount(),
					pool.CanceledAcquireCount()-before.CanceledAcquireCount(),
					pool.AcquireDuration()-before.AcquireDuration(),
					pool.EmptyAcquireWaitTime()-before.EmptyAcquireWaitTime(),
					pool.AcquiredConns(),
					pool.MaxConns(),
					pool.IdleConns(),
					pool.ConstructingConns(),
				)
			}
			if elapsed, bound := time.Since(changed), streamCheck.Interval+streamCheck.Timeout; elapsed > bound {
				t.Fatalf("idle stream after %s ended after %s, want within %s", tc.name, elapsed, bound)
			}
		})
	}
}

func TestIdleDashboardStreamClosesAfterSuspension(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t, time.Hour)
	access, _, err := f.machine.IssueWebSession(t.Context(), f.userID, netip.Addr{}, "stream")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), streamWait)
	defer cancel()
	ctx, info := connect.NewClientContext(ctx)
	info.RequestHeader().Set("Cookie", "__Host-loco_session="+access)
	info.RequestHeader().Set("Connect-Protocol-Version", "1")
	stream := f.open(ctx, t, streamHTTPClients(t, f.server(f.machine), ""))
	if _, err = f.queries.SetUserStatus(t.Context(), genDb.SetUserStatusParams{
		ID: f.userID, Status: genDb.UserStatusSuspended,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = stream.Receive(); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("dashboard stream after suspension = %v, want Unauthenticated", err)
	}
}

func TestIdleDeploymentWatchReportsDatabaseConnectionFailure(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t, time.Hour)
	var closing atomic.Bool
	connecting := make(chan struct{})
	config := f.pool.Config()
	config.MinConns = 0
	config.MinIdleConns = 0
	config.BeforeConnect = func(ctx context.Context, _ *pgx.ConnConfig) error {
		if !closing.Load() {
			return nil
		}
		close(connecting)
		<-ctx.Done()
		return ctx.Err()
	}
	validationPool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(validationPool.Close)
	machine := tvm.NewVendingMachine(genDb.New(validationPool), f.machine.Cfg)
	ctx, cancel := context.WithTimeout(t.Context(), streamWait)
	defer cancel()
	stream := f.open(ctx, t, streamHTTPClients(t, f.server(machine), f.issue(t, streamSession)))
	closing.Store(true)
	validationPool.Reset()
	select {
	case <-connecting:
	case <-ctx.Done():
		t.Fatal("stream did not attempt a new database connection")
	}
	// Closing a pool cancels its connection constructor, not the RPC request.
	validationPool.Close()
	if _, err = stream.Receive(); connect.CodeOf(err) != connect.CodeInternal {
		t.Fatalf("database connection failure = %v, want Internal", err)
	}
}

func TestDeploymentWatchReportsCanceledDependencyAsInternal(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t, 250*time.Millisecond)
	var failing atomic.Bool
	config := f.pool.Config()
	config.PrepareConn = func(context.Context, *pgx.Conn) (bool, error) {
		if failing.Load() {
			return true, context.Canceled
		}
		return true, nil
	}
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	f.deployments.db = pool
	ctx, cancel := context.WithTimeout(t.Context(), streamWait)
	defer cancel()
	stream := f.open(ctx, t, streamHTTPClients(t, f.server(f.machine), f.issue(t, streamSession)))
	failing.Store(true)
	if _, err = stream.Receive(); connect.CodeOf(err) != connect.CodeInternal {
		t.Fatalf("watch canceled by its dependency = %v, want Internal", err)
	}
}

func TestOwnedDeploymentWatchSurvivesIssuerDeletionUntilRevocation(t *testing.T) {
	t.Parallel()
	f := newWatchFixture(t, 250*time.Millisecond)
	revoker, _, err := f.machine.Issue(
		t.Context(), "revoker", f.userID, f.resource(), f.scopes(genDb.ScopeAdmin), time.Hour,
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), streamWait)
	defer cancel()
	stream := f.open(ctx, t, streamHTTPClients(t, f.server(f.machine), f.issue(t, streamOwned)))
	if err = f.queries.DeleteUser(t.Context(), f.userID); err != nil {
		t.Fatal(err)
	}
	if err = f.queries.InsertDeploymentActivity(t.Context(), genDb.InsertDeploymentActivityParams{
		DeploymentID: uuid.MustParse(f.deploymentID), Seq: 1, Revision: 1, At: time.Now(),
		Severity: activityInfo, Message: "after issuer deletion", Region: testRegion,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = stream.Receive(); err != nil {
		t.Fatalf("owned token after issuer deletion: %v", err)
	}
	// A second API instance revokes the first instance's credential through the RPC.
	// Its independently authenticated resource token also survives issuer deletion.
	secondMachine := tvm.NewVendingMachine(f.queries, f.machine.Cfg)
	secondAPI := streamCredentialServer(secondMachine)
	tokenv1connect.RegisterTokenServiceHandler(
		secondAPI,
		NewTokenServer(f.pool, f.queries, secondMachine, limits.Defaults()),
	)
	if _, err = streamHTTPClients(t, secondAPI, revoker).Token.RevokeToken(t.Context(), &tokenv1.RevokeTokenRequest{
		Name: "stream", EntityType: tokenv1.EntityType_ENTITY_TYPE_RESOURCE, EntityId: f.resourceID.String(),
	}); err != nil {
		t.Fatal(err)
	}
	for err == nil {
		_, err = stream.Receive()
	}
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("owned token after second API revocation = %v", err)
	}
}

// watchFixture is a deployment to watch and the credentials that may watch it.
type watchFixture struct {
	*deployFixture
	machine      *tvm.VendingMachine
	deployments  *DeploymentServer
	deploymentID string
}

// newWatchFixture creates a deployment whose watch reads it once every poll.
func newWatchFixture(t *testing.T, poll time.Duration) watchFixture {
	t.Helper()
	f := newDeployFixture(t)
	created, err := createTestDeployment(t, f, sameRegionSpec)
	if err != nil {
		t.Fatal(err)
	}
	deployments, _ := f.deploymentWriter(t)
	deployments.notifier = pgnotify.New(f.pool.Config().ConnConfig, "deployment_activity", poll)
	return watchFixture{
		deployFixture: f, machine: testMachine(f.queries),
		deployments: deployments, deploymentID: created.GetDeploymentId(),
	}
}

func (f watchFixture) resource() genDb.Entity {
	return genDb.Entity{Type: genDb.EntityTypeResource, ID: f.resourceID}
}

func (f watchFixture) scopes(scope genDb.Scope) []genDb.EntityScope {
	return []genDb.EntityScope{{EntityType: genDb.EntityTypeResource, EntityID: f.resourceID, Scope: scope}}
}

func (f watchFixture) issue(t *testing.T, kind streamCredential) string {
	t.Helper()
	if kind == streamSession {
		token, _, err := f.machine.IssueSession(t.Context(), f.userID, netip.Addr{}, "stream")
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	owner := genDb.Entity{Type: genDb.EntityTypeUser, ID: f.userID}
	if kind == streamOwned {
		owner = f.resource()
	}
	token, _, err := f.machine.Issue(t.Context(), "stream", f.userID, owner, f.scopes(genDb.ScopeRead), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// server serves the deployments to callers that machine authenticates.
func (f watchFixture) server(machine *tvm.VendingMachine) *connect.Server {
	server := streamCredentialServer(machine)
	deploymentv1connect.RegisterDeploymentServiceHandler(server, f.deployments)
	return server
}

// open watches the deployment until the test ends and returns once the first message arrived.
func (f watchFixture) open(
	ctx context.Context, t *testing.T, clients *rpc.Clients,
) deploymentv1connect.DeploymentServiceWatchDeploymentClientStream {
	t.Helper()
	stream, err := clients.Deployment.WatchDeployment(
		ctx, &deploymentv1.WatchDeploymentRequest{DeploymentId: f.deploymentID},
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := stream.Close(); closeErr != nil {
			t.Errorf("close: %v", closeErr)
		}
	})
	if _, err = stream.Receive(); err != nil {
		t.Fatalf("first message: %v", err)
	}
	return stream
}

// The recheck timeout leaves room for the recheck's database reads on a loaded machine.
var streamCheck = auth.StreamConfig{Interval: 5 * time.Second, Timeout: 5 * time.Second}

// A stream ends within one recheck interval plus timeout of an access change; clients wait twice that.
var streamWait = 2 * (streamCheck.Interval + streamCheck.Timeout)

func streamCredentialServer(machine *tvm.VendingMachine) *connect.Server {
	return connect.NewServer(interceptor.NewErrorInterceptor(), interceptor.NewAuthInterceptor(
		machine, streamCheck,
	).WebCookies(auth.NewWebCookies("https://app.loco.test", nil)).Interceptor())
}

func streamHTTPClients(t *testing.T, server *connect.Server, token string) *rpc.Clients {
	t.Helper()
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	endpoint := httptest.NewServer(auth.StreamTransport(mux))
	t.Cleanup(endpoint.Close)
	return rpc.ForHost(endpoint.URL, token)
}

func TestIdleLogTailClosesAfterRevocation(t *testing.T) {
	t.Parallel()
	clickhouse := newTestClickHouse(t)
	f := newDeployFixture(t)
	parents, err := f.queries.GetWorkspaceOrganizationIDByResourceID(t.Context(), f.resourceID)
	if err != nil {
		t.Fatal(err)
	}
	workspaceID := parents.WorkspaceID
	machine := testMachine(f.queries)
	token, _, err := machine.Issue(t.Context(), "stream", f.userID,
		genDb.Entity{Type: genDb.EntityTypeWorkspace, ID: workspaceID},
		[]genDb.EntityScope{{EntityType: genDb.EntityTypeWorkspace, EntityID: workspaceID, Scope: genDb.ScopeRead}},
		time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	server := streamCredentialServer(machine)
	observabilityv1connect.RegisterObservabilityServiceHandler(server,
		NewObservabilityServer(clickhouse, authz.New(f.queries), f.queries, observabilityTestConfig))
	started := time.Now()
	insertLogs(t, clickhouse, started, "before revocation", map[string]string{
		workspaceAttribute: workspaceID.String(), environmentAttribute: uuid.NewString(),
	}, 1)
	ctx, cancel := context.WithTimeout(t.Context(), streamWait)
	defer cancel()
	stream, err := streamHTTPClients(t, server, token).Observability.TailLogs(
		ctx,
		&observabilityv1.TailLogsRequest{
			Scope: &observabilityv1.Scope{WorkspaceId: workspaceID.String()},
			Params: &observabilityv1.TailLogsParams{
				StartTime: timestamppb.New(started.Add(-time.Second)),
			},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	// Wait for one real log entry before revoking; the remaining stream is idle.
	if _, err = stream.Receive(); err != nil {
		t.Fatal(err)
	}
	if err = machine.Revoke(t.Context(), token); err != nil {
		t.Fatal(err)
	}
	if _, err = stream.Receive(); connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("idle log tail = %v, want Unauthenticated", err)
	}
}
