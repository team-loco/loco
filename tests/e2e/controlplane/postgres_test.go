package controlplane

import (
	"strconv"
	"testing"
)

//nolint:thelper // a step of TestControlPlane
func (cp *controlPlane) checkDatabasePooling(t *testing.T) {
	// Two API pools keep 40 client connections warm. The poolers share at most
	// ten query backends; session-scoped migrations and listeners stay direct.
	count, err := strconv.Atoi(cp.psql(t,
		"SELECT count(*) FROM pg_stat_activity WHERE usename = 'loco' AND backend_type = 'client backend'",
	))
	if err != nil {
		t.Fatal(err)
	}
	if count >= 40 {
		t.Fatalf("two APIs still use %d PostgreSQL backends despite transaction pooling", count)
	}
	t.Logf("two API replicas with 40 warm clients use %d PostgreSQL backends including direct listeners", count)
	selector := "cnpg.io/poolerName=" + postgresCluster + "-pooler"
	c.MustKubectl(t, "-n", cp.namespace, "delete", "pods", "-l", selector, "--wait=true")
	if err := c.WaitDeployments(t.Context(), cp.namespace, selector, installTimeout); err != nil {
		t.Fatal(err)
	}
	// This is an authenticated API call that reads PostgreSQL, writes the secret
	// metadata and exercises OpenBao after the old PgBouncer sockets disappeared.
	cp.secrets.setOnceTheAPILogsIn(t, "AFTER_UPGRADE")
}
