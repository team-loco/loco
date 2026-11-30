package purge_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"google.golang.org/protobuf/proto"

	"github.com/team-loco/loco/api/db/dbtest"
	"github.com/team-loco/loco/api/purge"
	telemetryv1 "github.com/team-loco/loco/gen/go/loco/telemetry/v1"
	"github.com/team-loco/loco/internal/bearer"
	"github.com/team-loco/loco/internal/ingesttoken"
	"github.com/team-loco/loco/internal/ingesttoken/ingesttest"
)

const (
	testDelay         = 20 * time.Minute
	testTokenLifetime = time.Minute
	testRunTimeout    = 30 * time.Second
)

var (
	errProxyDown    = errors.New("proxy unavailable")
	testOrgID       = uuid.MustParse("0199e0a4-0000-7000-8000-00000000a001")
	testWorkspaceID = uuid.MustParse("0199e0a4-0000-7000-8000-00000000b001")
	testResourceID  = uuid.MustParse("0199e0a4-0000-7000-8000-00000000c001")
)

// fakeProxy records each purge call and the purge token that authorized it.
type fakeProxy struct {
	mu     sync.Mutex
	err    error
	calls  []*telemetryv1.PurgeRequest
	tokens []string
	called chan struct{}
}

func newFakeProxy() *fakeProxy {
	return &fakeProxy{called: make(chan struct{}, 1)}
}

func (p *fakeProxy) Purge(ctx context.Context, req *telemetryv1.PurgeRequest) (*telemetryv1.PurgeResponse, error) {
	info, _ := connect.CallInfoForClientContext(ctx)
	token, _ := bearer.FromHeader(info.RequestHeader())
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, req)
	p.tokens = append(p.tokens, token)
	select {
	case p.called <- struct{}{}:
	default:
	}
	return &telemetryv1.PurgeResponse{}, p.err
}

func testSigner(t *testing.T) ingesttest.Signer {
	t.Helper()
	signer, err := ingesttest.NewSigner("current")
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func TestWorkerPurgesTheJobsScopeWithAPurgeToken(t *testing.T) {
	signer := testSigner(t)
	keys := ingesttest.KeySet([]ingesttest.Signer{signer})
	for name, tc := range map[string]struct {
		args purge.Args
		want *telemetryv1.PurgeRequest
	}{
		"resource": {purge.Resource(testWorkspaceID, testResourceID), &telemetryv1.PurgeRequest{
			Scope: &telemetryv1.PurgeRequest_Resource{Resource: &telemetryv1.ResourceScope{
				WorkspaceId: testWorkspaceID.String(), ResourceId: testResourceID.String(),
			}},
		}},
		"workspace": {purge.Workspace(testWorkspaceID), &telemetryv1.PurgeRequest{
			Scope: &telemetryv1.PurgeRequest_WorkspaceId{WorkspaceId: testWorkspaceID.String()},
		}},
		"organization": {purge.Org(testOrgID), &telemetryv1.PurgeRequest{
			Scope: &telemetryv1.PurgeRequest_OrganizationId{OrganizationId: testOrgID.String()},
		}},
	} {
		proxy := newFakeProxy()
		worker := purge.NewWorker(proxy, signer, testTokenLifetime)
		if err := worker.Work(t.Context(), &river.Job[purge.Args]{Args: tc.args}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(proxy.calls) != 1 || !proto.Equal(proxy.calls[0], tc.want) {
			t.Errorf("%s: purged %v, want %v", name, proxy.calls, tc.want)
		}
		if err := ingesttoken.VerifyPurge(proxy.tokens[0], keys, time.Now()); err != nil {
			t.Errorf("%s: purge token: %v", name, err)
		}
	}
}

func TestWorkerFailsWhenTheProxyFails(t *testing.T) {
	proxy := newFakeProxy()
	proxy.err = errProxyDown
	worker := purge.NewWorker(proxy, testSigner(t), testTokenLifetime)
	err := worker.Work(t.Context(), &river.Job[purge.Args]{Args: purge.Workspace(testWorkspaceID)})
	if !errors.Is(err, errProxyDown) {
		t.Fatalf("Work = %v, want %v", err, errProxyDown)
	}
}

func countJobs(t *testing.T, tx interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) int {
	t.Helper()
	var count int
	if err := tx.QueryRow(t.Context(), "SELECT count(*) FROM river_job").Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestEnqueueRollsBackWithItsTransaction(t *testing.T) {
	pool := dbtest.NewPool(t)
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{})
	if err != nil {
		t.Fatal(err)
	}
	queue := purge.NewQueue(client, testDelay)
	err = pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		if enqueueErr := queue.Enqueue(t.Context(), tx, purge.Workspace(testWorkspaceID)); enqueueErr != nil {
			return enqueueErr
		}
		if got := countJobs(t, tx); got != 2 {
			t.Errorf("jobs inside the transaction = %d, want 2", got)
		}
		return errProxyDown
	})
	if !errors.Is(err, errProxyDown) {
		t.Fatal(err)
	}
	if got := countJobs(t, pool); got != 0 {
		t.Fatalf("jobs after rollback = %d, want 0", got)
	}
}

func TestNilQueueEnqueuesNothing(t *testing.T) {
	pool := dbtest.NewPool(t)
	var queue *purge.Queue
	err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		return queue.Enqueue(t.Context(), tx, purge.Org(testOrgID))
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := countJobs(t, pool); got != 0 {
		t.Fatalf("jobs = %d, want 0", got)
	}
}

func TestQueuedPurgeRunsAtOnceAndAgainAfterTheDelay(t *testing.T) {
	pool := dbtest.NewPool(t)
	proxy := newFakeProxy()
	workers := river.NewWorkers()
	river.AddWorker(workers, purge.NewWorker(proxy, testSigner(t), testTokenLifetime))
	client, err := river.NewClient(riverpgxv5.New(pool), &river.Config{
		Queues:  map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: 1}},
		Workers: workers,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = client.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if stopErr := client.Stop(context.Background()); stopErr != nil {
			t.Error(stopErr)
		}
	})
	queue := purge.NewQueue(client, testDelay)
	if err = pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		return queue.Enqueue(t.Context(), tx, purge.Resource(testWorkspaceID, testResourceID))
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-proxy.called:
	case <-time.After(testRunTimeout):
		t.Fatal("the immediate purge did not run")
	}
	var scheduled int
	if err = pool.QueryRow(t.Context(),
		"SELECT count(*) FROM river_job WHERE state = 'scheduled' AND scheduled_at > now() + interval '19 minutes'",
	).Scan(&scheduled); err != nil {
		t.Fatal(err)
	}
	if scheduled != 1 {
		t.Fatalf("scheduled purges = %d, want the one %s later", scheduled, testDelay)
	}
	proxy.mu.Lock()
	defer proxy.mu.Unlock()
	if got := proxy.calls[0].GetResource().GetResourceId(); got != testResourceID.String() {
		t.Fatalf("purged resource %q, want %q", got, testResourceID)
	}
}
