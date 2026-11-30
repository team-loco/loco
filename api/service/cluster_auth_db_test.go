package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/team-loco/loco/api/tvm"
)

func TestClusterAssertionDoesNotWaitOnExpiredAssertions(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	insertExpiredAssertion(t, f, f.otherCluster)

	// An open transaction holding the expired row's lock stands in for a concurrent sweep.
	sweep, err := f.pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := sweep.Rollback(context.Background()); err != nil {
			t.Error(err)
		}
	})
	if _, err := sweep.Exec(t.Context(), `DELETE FROM cluster_assertions WHERE expires_at < NOW()`); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	clusters := NewClusterAuthenticator(f.queries, testAgentConfig().AssertionMaxLifetime)
	if _, err := clusters.Authenticate(ctx, "Bearer "+testAssertion(t, f.clusterID)); err != nil {
		t.Fatalf("Authenticate while another transaction deletes expired assertions: %v", err)
	}
}

func TestTokenCleanupSweepsExpiredClusterAssertions(t *testing.T) {
	t.Parallel()
	f := newDeployFixture(t)
	clusters := NewClusterAuthenticator(f.queries, testAgentConfig().AssertionMaxLifetime)
	if _, err := clusters.Authenticate(t.Context(), "Bearer "+testAssertion(t, f.clusterID)); err != nil {
		t.Fatal(err)
	}
	insertExpiredAssertion(t, f, f.otherCluster)

	if err := tvm.NewVendingMachine(f.queries, tvm.Config{}).Cleanup(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if expired := assertionCount(t, f, f.otherCluster); expired != 0 {
		t.Fatalf("expired assertions = %d, want 0", expired)
	}
	if live := assertionCount(t, f, f.clusterID); live != 1 {
		t.Fatalf("live assertions = %d, want 1", live)
	}
}

func insertExpiredAssertion(t *testing.T, f *deployFixture, clusterID uuid.UUID) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(),
		`INSERT INTO cluster_assertions (cluster_id, jti, expires_at) VALUES ($1, $2, NOW() - INTERVAL '1 hour')`,
		clusterID, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
}

func assertionCount(t *testing.T, f *deployFixture, clusterID uuid.UUID) int {
	t.Helper()
	var n int
	if err := f.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM cluster_assertions WHERE cluster_id = $1`, clusterID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
