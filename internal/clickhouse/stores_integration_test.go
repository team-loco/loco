package clickhouse

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/team-loco/loco/internal/clickhouse/clickhousetest"
	"github.com/team-loco/loco/internal/clickhouse/migrations"
)

// chartValues is the control-plane chart's values, whose ClickHouse users the API and ingest connect as.
const chartValues = "../../charts/loco-control-plane/values.yaml"

// storeFixture is a migrated database and a client connected as the chart's reader user, the API's user.
type storeFixture struct {
	db     *clickhousetest.Database
	reader *Client
}

func newStoreFixture(t *testing.T) *storeFixture {
	t.Helper()
	db := clickhousetest.New(t, "loco_obs_store_test_")
	if err := migrations.Up(t.Context(), migrations.Config{DSN: db.DSN, Database: db.Name}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	url := db.GrantedUser(t, readerGrants(t, db.Name)...)
	reader, err := NewClient(url, db.Name, testMaxConns, testQueryTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	return &storeFixture{db: db, reader: reader}
}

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

func (f *storeFixture) exec(t *testing.T, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if err := f.db.Admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func TestHealthReadsTheServerAsTheReader(t *testing.T) {
	f := newStoreFixture(t)
	before, err := f.reader.Health(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if before.ReplicatedTables != 0 || before.ReplicationQueue != 0 {
		t.Fatalf("a database without replicated tables reports %+v", before)
	}
	table := f.db.Name + ".replicated"
	path := "/clickhouse/tables/" + f.db.Name + "/replicated"
	f.exec(t,
		"CREATE TABLE "+table+" (k UInt64) ENGINE = ReplicatedMergeTree('"+path+"', 'a') ORDER BY k",
		"CREATE TABLE "+table+"_lagging (k UInt64) ENGINE = ReplicatedMergeTree('"+path+"', 'b') ORDER BY k",
		"SYSTEM STOP MERGES "+table,
		"SYSTEM STOP FETCHES "+table+"_lagging",
		"INSERT INTO "+table+" VALUES (1)",
		"INSERT INTO "+table+" VALUES (2)",
		"INSERT INTO "+table+" VALUES (3)",
	)
	if err = f.db.Admin.Exec(t.Context(), "INSERT INTO "+table+" VALUES ('not a number')"); err == nil {
		t.Fatal("inserting a string into a UInt64 column succeeded")
	}
	if _, err = f.reader.WorkspaceStorage(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err = f.reader.conn.Exec(t.Context(), "SELECT * FROM "+f.db.Name+".missing"); err == nil {
		t.Fatal("reading a missing table succeeded")
	}

	after, err := f.reader.Health(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Disks) == 0 || after.Disks[0].Name == "" || after.Disks[0].UsedBytes == 0 ||
		after.Disks[0].FreeBytes == 0 {
		t.Errorf("disks = %+v, want the server's disks with their used and free bytes", after.Disks)
	}
	if after.ActiveParts < before.ActiveParts+3 || after.MaxPartitionParts < 3 {
		t.Errorf("parts = %d, most in a partition = %d, want 3 more parts than %d and one partition with 3",
			after.ActiveParts, after.MaxPartitionParts, before.ActiveParts)
	}
	if after.ReplicatedTables != 2 || after.ReplicationQueue == 0 {
		t.Errorf("replicated tables = %d, queue = %d, want 2 tables and the lagging replica's fetches queued",
			after.ReplicatedTables, after.ReplicationQueue)
	}
	if after.FailedQueries <= before.FailedQueries || after.FailedInserts <= before.FailedInserts {
		t.Errorf("failed queries %d -> %d, inserts %d -> %d, want both to grow",
			before.FailedQueries, after.FailedQueries, before.FailedInserts, after.FailedInserts)
	}
	if after.StartedAt.IsZero() || after.StartedAt.After(before.StartedAt.Add(testQueryTimeout)) {
		t.Errorf("started at %v, then %v, want the server's one start time", before.StartedAt, after.StartedAt)
	}
}

func TestWorkspaceStorageSplitsEachTableByWorkspace(t *testing.T) {
	f := newStoreFixture(t)
	const (
		heavy = "11111111-1111-1111-1111-111111111111"
		light = "22222222-2222-2222-2222-222222222222"
	)
	for table, columns := range map[string]string{logsTable: "Timestamp, Body", gaugeTable: "TimeUnix, MetricName"} {
		for workspace, rows := range map[string]int{heavy: 90000, light: 10000} {
			f.exec(t, "INSERT INTO "+f.db.Name+"."+table+" (ResourceAttributes, "+columns+") "+
				"SELECT map('loco.workspace.id', '"+workspace+"', 'loco.retention.days', '30'), now64(9), "+
				"concat('row ', toString(number), ' ', hex(cityHash64(number))) FROM numbers("+strconv.Itoa(rows)+")")
		}
	}
	storage, err := f.reader.WorkspaceStorage(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var total float64
	if err = f.db.Admin.QueryRow(t.Context(),
		"SELECT toFloat64(sum(bytes_on_disk)) FROM system.parts WHERE active AND database = ?", f.db.Name,
	).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if len(storage) != 2 || storage[heavy] < 5*storage[light] || storage[light] == 0 {
		t.Fatalf("storage = %v, want %s at about 9 times %s", storage, heavy, light)
	}
	if sum := storage[heavy] + storage[light]; sum < 0.99*total || sum > 1.01*total {
		t.Errorf("workspaces hold %.0f bytes, the database's parts %.0f", sum, total)
	}
}

func TestTelemetryTablesAreEveryTableSortedByWorkspace(t *testing.T) {
	f := newStoreFixture(t)
	rows, err := f.db.Admin.Query(t.Context(), "SELECT name FROM system.tables WHERE database = ? "+
		"AND engine LIKE '%MergeTree' AND sorting_key LIKE 'WorkspaceId%'", f.db.Name)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var table string
		if err = rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, table)
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	var withWorkspace uint64
	if err = f.db.Admin.QueryRow(t.Context(),
		"SELECT count() FROM system.columns WHERE database = ? AND name = 'WorkspaceId' AND table IN "+
			"(SELECT name FROM system.tables WHERE database = ? AND engine LIKE '%MergeTree')",
		f.db.Name, f.db.Name,
	).Scan(&withWorkspace); err != nil {
		t.Fatal(err)
	}
	slices.Sort(tables)
	want := slices.Sorted(slices.Values(TelemetryTables))
	if !slices.Equal(tables, want) || withWorkspace != uint64(len(want)) {
		t.Fatalf("tables sorted by WorkspaceId = %v of %d with one, TelemetryTables = %v", tables, withWorkspace, want)
	}
}
