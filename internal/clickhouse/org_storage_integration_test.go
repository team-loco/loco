package clickhouse

import (
	"crypto/rand"
	"strings"
	"testing"
	"time"

	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	"github.com/team-loco/loco/internal/clickhouse/clickhousetest"
	"github.com/team-loco/loco/internal/clickhouse/migrations"
)

var metricKinds = []string{"gauge", sumMetricType, "histogram", "exponential_histogram", "summary"}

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
	for _, kind := range metricKinds {
		insert := "INSERT INTO " + db.Name + ".otel_metrics_" + kind +
			" (TimeUnix, MetricName, ResourceAttributes) VALUES (?, 'm', ?)"
		if err = db.Admin.Exec(t.Context(), insert, now, tenant("narrow")); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	}
	span := "INSERT INTO " + db.Name +
		".otel_traces (Timestamp, TraceId, SpanId, ResourceAttributes) VALUES (?, 't', 's', ?)"
	if err = db.Admin.Exec(t.Context(), span, now, tenant("wide")); err != nil {
		t.Fatal(err)
	}

	storage, err := reader.OrgStorage(t.Context(), 3)
	if err != nil {
		t.Fatal(err)
	}
	orgs := storage.GetOrgs()
	if len(orgs) != 3 {
		t.Fatalf("organizations = %v, want wide, narrow and the unowned telemetry", orgs)
	}
	for i, want := range []string{"wide", "narrow", ""} {
		if orgs[i].GetOrgId() != want {
			t.Errorf("organization %d = %q, want %q", i, orgs[i].GetOrgId(), want)
		}
	}
	wide, narrow := orgs[0], orgs[1]
	if wide.GetLogBytes() <= narrow.GetLogBytes() {
		t.Errorf("logs: wide %d, narrow %d, want wide's 1 MB above narrow's 1000 short lines",
			wide.GetLogBytes(), narrow.GetLogBytes())
	}
	if wide.GetMetricBytes() != 0 {
		t.Errorf("wide metrics = %d, want none", wide.GetMetricBytes())
	}
	if narrow.GetMetricBytes() == 0 {
		t.Error("narrow metrics = 0, want its five metric tables' disk")
	}
	if narrow.GetTraceBytes() != 0 {
		t.Errorf("narrow traces = %d, want none", narrow.GetTraceBytes())
	}
	if wide.GetTraceBytes() == 0 {
		t.Error("wide traces = 0, want its span's disk")
	}
	if left := unattributed(storage); left > storage.GetTotalBytes()/100 {
		t.Errorf("unattributed = %d of %d bytes with nothing purged", left, storage.GetTotalBytes())
	}
	assertAddsUp(t, storage)

	top, err := reader.OrgStorage(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(top.GetOrgs()) != 1 || top.GetOrgs()[0].GetOrgId() != "wide" {
		t.Errorf("largest organization = %v, want only wide", top.GetOrgs())
	}
}

func TestOrgStorageLeavesPurgedDiskUnattributed(t *testing.T) {
	db := clickhousetest.New(t, "loco_obs_org_storage_test_")
	if err := migrations.Up(t.Context(), migrations.Config{DSN: db.DSN, Database: db.Name}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	reader, err := NewClient(db.GrantedUser(t, readerGrants(t, db.Name)...), db.Name, testMaxConns, testQueryTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	empty, err := reader.OrgStorage(t.Context(), 5)
	if err != nil {
		t.Fatalf("empty database: %v", err)
	}
	if len(empty.GetOrgs()) != 0 {
		t.Fatalf("empty database lists %v", empty.GetOrgs())
	}
	logs, err := db.Admin.PrepareBatch(
		t.Context(),
		"INSERT INTO "+db.Name+".otel_logs (Timestamp, Body, ResourceAttributes)",
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, org := range []string{"kept", "purged"} {
		for range 100 {
			if err = logs.Append(time.Now(), randomLine(), tenant(org)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err = logs.Send(); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"otel_logs", "otel_storage"} {
		purge := "DELETE FROM " + db.Name + "." + table + " WHERE OrganizationId = 'purged'"
		if err = db.Admin.Exec(t.Context(), purge); err != nil {
			t.Fatalf("%s: %v", purge, err)
		}
	}

	storage, err := reader.OrgStorage(t.Context(), 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(storage.GetOrgs()) != 1 || storage.GetOrgs()[0].GetOrgId() != "kept" {
		t.Fatalf("organizations = %v, want only kept", storage.GetOrgs())
	}
	kept, left := storage.GetOrgs()[0].GetLogBytes(), storage.GetUnattributed().GetLogBytes()
	if kept == 0 || left == 0 {
		t.Fatalf("kept %d, unattributed %d, want the purged half of the logs disk unattributed", kept, left)
	}
	if ratio := float64(left) / float64(kept); ratio < 0.8 || ratio > 1.25 {
		t.Errorf("unattributed %d against kept %d, want about the same: half the rows are purged", left, kept)
	}
	assertAddsUp(t, storage)
}

// assertAddsUp checks the organizations and the unattributed disk split the whole telemetry disk, but rounding.
func assertAddsUp(t *testing.T, storage *clusterv1.ListOrgTelemetryStorageResponse) {
	t.Helper()
	sum := unattributed(storage)
	for _, org := range storage.GetOrgs() {
		sum += org.GetLogBytes() + org.GetMetricBytes() + org.GetTraceBytes()
	}
	slack := int64(len(storage.GetOrgs())+1) * 7
	if sum > storage.GetTotalBytes() {
		t.Errorf("estimates add up to %d, above the %d bytes on disk", sum, storage.GetTotalBytes())
	}
	if storage.GetTotalBytes()-sum > slack {
		t.Errorf("estimates add up to %d of %d bytes on disk, want all of it", sum, storage.GetTotalBytes())
	}
}

func unattributed(storage *clusterv1.ListOrgTelemetryStorageResponse) int64 {
	left := storage.GetUnattributed()
	return left.GetLogBytes() + left.GetMetricBytes() + left.GetTraceBytes()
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
