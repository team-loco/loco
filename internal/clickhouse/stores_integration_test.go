package clickhouse

import (
	"os"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/team-loco/loco/internal/clickhouse/clickhousetest"
	"github.com/team-loco/loco/internal/clickhouse/migrations"
)

// chartValues is the control-plane chart's values, whose ClickHouse users the API and ingest connect as.
const chartValues = "../../charts/loco-control-plane/values.yaml"

// readerGrants is the chart's grants to the user that may read the telemetry database, on database instead.
func readerGrants(t *testing.T, database string) []string {
	t.Helper()
	raw, err := os.ReadFile(chartValues)
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		ClickHouse struct {
			ClickHouse struct {
				Database string `json:"database"`
				Users    []struct {
					Grants []string `json:"grants"`
				} `json:"users"`
			} `json:"clickhouse"`
		} `json:"clickhouse"`
	}
	if err = yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	chart := values.ClickHouse.ClickHouse
	for _, user := range chart.Users {
		if slices.Contains(user.Grants, "GRANT SELECT ON "+chart.Database+".*") {
			grants := make([]string, len(user.Grants))
			for i, grant := range user.Grants {
				grants[i] = strings.ReplaceAll(grant, " "+chart.Database+".", " "+database+".")
			}
			return grants
		}
	}
	t.Fatalf("no user in %s may read %s", chartValues, chart.Database)
	return nil
}

func TestHealthReadsTheServerAsTheReader(t *testing.T) {
	db := clickhousetest.New(t, "loco_obs_store_test_")
	if err := migrations.Up(t.Context(), migrations.Config{DSN: db.DSN, Database: db.Name}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	reader, err := NewClient(db.GrantedUser(t, readerGrants(t, db.Name)...), db.Name, testMaxConns, testQueryTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	before, err := reader.Health(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	table := db.Name + ".parts"
	for _, statement := range []string{
		"CREATE TABLE " + table + " (k UInt64) ENGINE = MergeTree ORDER BY k",
		"SYSTEM STOP MERGES " + table,
		"INSERT INTO " + table + " VALUES (1)",
		"INSERT INTO " + table + " VALUES (2)",
		"INSERT INTO " + table + " VALUES (3)",
	} {
		if err = db.Admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err = db.Admin.Exec(t.Context(), "INSERT INTO "+table+" VALUES ('not a number')"); err == nil {
		t.Fatal("inserting a string into a UInt64 column succeeded")
	}

	after, err := reader.Health(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Disks) == 0 {
		t.Fatal("the server reports no disks")
	}
	disk := after.Disks[0]
	if disk.Name == "" {
		t.Errorf("disk = %+v, want its name", disk)
	}
	if disk.UsedBytes == 0 || disk.FreeBytes == 0 {
		t.Errorf("disk = %+v, want its used and free bytes", disk)
	}
	if after.ActiveParts < before.ActiveParts+3 {
		t.Errorf("parts = %d, want 3 more than %d", after.ActiveParts, before.ActiveParts)
	}
	if after.MaxPartitionParts < 3 {
		t.Errorf("most parts in a partition = %d, want the table's 3", after.MaxPartitionParts)
	}
	if after.FailedInserts <= before.FailedInserts {
		t.Errorf("failed inserts %d -> %d, want them to grow", before.FailedInserts, after.FailedInserts)
	}
}
