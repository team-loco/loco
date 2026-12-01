package clickhouse

import (
	"crypto/rand"
	"strings"
	"testing"
	"time"

	"github.com/team-loco/loco/internal/clickhouse/clickhousetest"
	"github.com/team-loco/loco/internal/clickhouse/migrations"
)

func TestOrgStorageChargesEachOrganizationItsOwnBytes(t *testing.T) {
	db := clickhousetest.New(t, "loco_obs_org_storage_test_")
	if err := migrations.Up(t.Context(), migrations.Config{DSN: db.DSN, Database: db.Name}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	reader, err := NewClient(db.GrantedUser(t, readerGrants(t, db.Name)...), db.Name, testMaxConns, testQueryTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	now := time.Now()
	logs, err := db.Admin.PrepareBatch(
		t.Context(),
		"INSERT INTO "+db.Name+".otel_logs (Timestamp, Body, ResourceAttributes)",
	)
	if err != nil {
		t.Fatal(err)
	}
	// wide writes 10 long random lines and narrow 1000 short ones, so wide has the fewer rows and the more bytes.
	for range 10 {
		if err = logs.Append(now, randomLine(), tenant("wide")); err != nil {
			t.Fatal(err)
		}
	}
	for range 1000 {
		if err = logs.Append(now, "ok", tenant("narrow")); err != nil {
			t.Fatal(err)
		}
	}
	if err = logs.Append(now, "loco", map[string]string{"loco.retention.days": "30"}); err != nil {
		t.Fatal(err)
	}
	if err = logs.Send(); err != nil {
		t.Fatal(err)
	}
	gauge := "INSERT INTO " + db.Name +
		".otel_metrics_gauge (TimeUnix, MetricName, Value, ResourceAttributes) VALUES (?, 'm', 1, ?)"
	if err = db.Admin.Exec(t.Context(), gauge, now, tenant("narrow")); err != nil {
		t.Fatal(err)
	}

	orgs, total, err := reader.OrgStorage(t.Context(), 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(orgs) != 3 {
		t.Fatalf("organizations = %+v, want wide, narrow and the unowned telemetry", orgs)
	}
	wide, narrow := orgs[0], orgs[1]
	if wide.OrganizationID != "wide" || narrow.OrganizationID != "narrow" || orgs[2].OrganizationID != "" {
		t.Errorf("order = %+v, want wide, narrow, then the unowned telemetry", orgs)
	}
	if wide.Logs <= narrow.Logs {
		t.Errorf("logs: wide %d, narrow %d, want wide's 1 MB above narrow's 1000 short lines", wide.Logs, narrow.Logs)
	}
	if wide.Metrics != 0 || narrow.Metrics == 0 {
		t.Errorf("metrics: wide %d, narrow %d, want only narrow's", wide.Metrics, narrow.Metrics)
	}
	var sum int64
	for _, org := range orgs {
		sum += org.Logs + org.Metrics + org.Traces
	}
	if sum == 0 || sum > total || total-sum > int64(len(orgs))*3 {
		t.Errorf("estimates add up to %d of %d bytes on disk, want all of it but rounding", sum, total)
	}

	top, _, err := reader.OrgStorage(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(top) != 1 || top[0].OrganizationID != "wide" {
		t.Errorf("largest organization = %+v, want only wide", top)
	}
}

func tenant(org string) map[string]string {
	return map[string]string{
		"loco.organization.id": org,
		"loco.workspace.id":    org + "-workspace",
		"loco.resource.id":     org + "-resource",
		"loco.retention.days":  "30",
	}
}

// randomLine is 100 KB of text that compresses poorly.
func randomLine() string {
	var line strings.Builder
	for line.Len() < 100_000 {
		line.WriteString(rand.Text())
	}
	return line.String()
}
