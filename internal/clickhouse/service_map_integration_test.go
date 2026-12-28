package clickhouse

import (
	"cmp"
	"fmt"
	"slices"
	"testing"
	"time"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/internal/clickhouse/clickhousetest"
	"github.com/team-loco/loco/internal/clickhouse/migrations"
)

const (
	kindClient  = "Client"
	kindServer  = "Server"
	statusOK    = "Ok"
	statusError = "Error"
	hostKey     = "server.address"

	mapWeb    = "web"
	mapAPI    = "api"
	mapWorker = "worker"
	// mapHidden is a resource of the environment the caller did not ask for.
	mapHidden = "hidden"

	webCallsAPI = "web>api"
	webFailsAPI = webCallsAPI + "!"
)

var mapResourceIDs = map[string]string{
	mapWeb:    testResourceID,
	mapAPI:    "aaaaaaaa-0000-0000-0000-000000000001",
	mapWorker: testWorkerResourceID,
	mapHidden: "aaaaaaaa-0000-0000-0000-000000000002",
}

// mapSpan is a span of the trace its test case holds; an empty workspace or environment is the test's.
type mapSpan struct {
	resource, id, parent, kind, status string
	attributes                         map[string]string
	workspace, environment             string
}

func (f *queryFixture) insertMapSpans(t *testing.T, at time.Time, trace string, spans []mapSpan) {
	t.Helper()
	batch, err := f.conn.PrepareBatch(t.Context(), "INSERT INTO otel_traces "+
		"(Timestamp, TraceId, SpanId, ParentSpanId, SpanKind, StatusCode, SpanAttributes, ResourceAttributes)")
	if err != nil {
		t.Fatal(err)
	}
	for _, span := range spans {
		attributes := span.attributes
		if attributes == nil {
			attributes = map[string]string{}
		}
		if err = batch.Append(at, trace, span.id, span.parent, span.kind, span.status, attributes,
			tenantAttributes(
				cmp.Or(span.workspace, testWorkspaceID), cmp.Or(span.environment, testEnvironmentID),
				mapResourceIDs[span.resource],
			)); err != nil {
			t.Fatal(err)
		}
	}
	if err = batch.Send(); err != nil {
		t.Fatal(err)
	}
}

func mapQuery(start, end time.Time) ServiceMapQuery {
	q := ServiceMapQuery{WorkspaceID: testWorkspaceID, EnvironmentID: testEnvironmentID, Start: start, End: end}
	for _, name := range []string{mapWeb, mapAPI, mapWorker} {
		q.Resources = append(q.Resources, ResourceName{ID: mapResourceIDs[name], Name: name})
	}
	return q
}

// mapLines writes each line as caller>callee, with a ! when most of its calls failed.
func mapLines(response *observabilityv1.QueryServiceMapResponse) []string {
	names := map[string]string{}
	for name, id := range mapResourceIDs {
		names[id] = name
	}
	lines := make([]string, 0, len(response.GetLines()))
	for _, line := range response.GetLines() {
		text := names[line.GetCallerResourceId()] + ">" + names[line.GetCalleeResourceId()]
		if line.GetMostlyFailed() {
			text += "!"
		}
		lines = append(lines, text)
	}
	slices.Sort(lines)
	return lines
}

func callTo(host string) map[string]string { return map[string]string{hostKey: host} }

func TestServiceMapLines(t *testing.T) {
	f := newQueryFixture(t)
	namespace := ".loco-ws-" + testEnvironmentID
	client := func(id, status, host string) mapSpan {
		return mapSpan{resource: mapWeb, id: id, kind: kindClient, status: status, attributes: callTo(host)}
	}
	server := func(resource, id, parent, status string) mapSpan {
		return mapSpan{resource: resource, id: id, parent: parent, kind: kindServer, status: status}
	}
	for i, tc := range []struct {
		name  string
		spans []mapSpan
		want  []string
	}{
		{"a private hostname", []mapSpan{client("1", statusOK, "api")}, []string{webCallsAPI}},
		{"a private hostname with a port", []mapSpan{client("1", statusOK, "api:8080")}, []string{webCallsAPI}},
		{"a URL", []mapSpan{
			{resource: mapWeb, id: "1", kind: kindClient, attributes: map[string]string{"url.full": "http://api:8080/a?b=c"}},
		}, []string{webCallsAPI}},
		{"a qualified hostname", []mapSpan{
			client("1", statusOK, "api"+namespace+".svc.cluster.local:50051"),
		}, []string{webCallsAPI}},
		{"another environment's qualified hostname", []mapSpan{
			client("1", statusOK, "api.loco-ws-"+testOtherEnvironmentID+".svc.cluster.local"),
		}, []string{}},
		{"a public hostname that starts with a resource's name", []mapSpan{
			client("1", statusOK, "api.example.com"),
		}, []string{}},
		{"a hostname no resource has", []mapSpan{client("1", statusOK, "nothing")}, []string{}},
		{"a hostname that is SQL", []mapSpan{client("1", statusOK, `api') OR 1=1 --`)}, []string{}},
		{"a hostname of a resource left out", []mapSpan{client("1", statusOK, mapHidden)}, []string{}},
		{"the callee's own span", []mapSpan{
			client("1", statusOK, "10.0.0.1"), server(mapAPI, "2", "1", statusOK),
		}, []string{webCallsAPI}},
		{"the callee's own span when it is left out", []mapSpan{
			client("1", statusOK, "10.0.0.1"), server(mapHidden, "2", "1", statusError),
		}, []string{}},
		{"a caller left out", []mapSpan{
			{resource: mapHidden, id: "1", kind: kindClient, attributes: callTo("api")}, server(mapAPI, "2", "1", statusOK),
		}, []string{}},
		{"a resource calling itself", []mapSpan{
			client("1", statusOK, mapWeb), server(mapWeb, "2", "1", statusOK),
		}, []string{}},
		{"half of the calls failing", []mapSpan{
			client("1", statusOK, "api"), client("2", statusError, "api"), server(mapAPI, "3", "2", statusError),
		}, []string{webCallsAPI}},
		{"most calls failing", []mapSpan{
			client("1", statusOK, "api"), client("2", statusError, "api"), client("3", statusError, "api"),
		}, []string{webFailsAPI}},
		{"a failure only the callee reports", []mapSpan{
			client("1", statusOK, "api"), server(mapAPI, "2", "1", statusError),
		}, []string{webFailsAPI}},
		{"one span calling two resources, one of which fails", []mapSpan{
			server(mapWeb, "1", "", statusError), server(mapAPI, "2", "1", statusError), server(mapWorker, "3", "1", statusOK),
		}, []string{webFailsAPI, "web>worker"}},
		{"one server span calling a resource three times, once failing", []mapSpan{
			server(mapWeb, "1", "", statusOK), server(mapAPI, "2", "1", statusError),
			server(mapAPI, "3", "1", statusOK), server(mapAPI, "4", "1", statusOK),
		}, []string{webCallsAPI}},
		{"another workspace's span under the same trace and parent", []mapSpan{
			client("1", statusOK, "10.0.0.1"),
			{resource: mapAPI, id: "2", parent: "1", kind: kindServer, status: statusError, workspace: testOtherWorkspaceID},
		}, []string{}},
		{"another environment's span under the same trace and parent", []mapSpan{
			client("1", statusOK, "10.0.0.1"),
			{resource: mapAPI, id: "2", parent: "1", kind: kindServer, status: statusError, environment: testOtherEnvironmentID},
		}, []string{}},
		{"an internal span as the caller", []mapSpan{
			{resource: mapWeb, id: "1", kind: "Internal"}, server(mapAPI, "2", "1", statusOK),
		}, []string{webCallsAPI}},
		{"another environment's caller", []mapSpan{
			{resource: mapWeb, id: "1", kind: kindClient, attributes: callTo("api"), environment: testOtherEnvironmentID},
		}, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := f.start.Add(time.Duration(i) * time.Second)
			f.insertMapSpans(t, at, fmt.Sprintf("%032x", i+1), tc.spans)
			response, err := f.client.QueryServiceMap(t.Context(), mapQuery(at, at))
			if err != nil {
				t.Fatal(err)
			}
			if got := mapLines(response); !slices.Equal(got, tc.want) {
				t.Fatalf("lines = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestServiceMapReadsTheNewestSliceThatFits stores four calls a second from web to api for 25,000
// seconds in one part, so every read costs whole 8,192-row granules. Another workspace's spans in the
// part are an hour newer.
func TestServiceMapReadsTheNewestSliceThatFits(t *testing.T) {
	db := clickhousetest.New(t, "loco_obs_service_map_")
	if err := migrations.Up(t.Context(), migrations.Config{DSN: db.DSN, Database: db.Name}); err != nil {
		t.Fatal(err)
	}
	// The API's own grants run the estimates and the read.
	client, err := NewClient(db.GrantedUser(t, readerGrants(t, db.Name)...), db.Name, testMaxConns, testQueryTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	const spans = 100_000
	// The spans end at noon, inside one day's partition with the hours around them.
	newest := time.Now().UTC().Truncate(24 * time.Hour).Add(-12 * time.Hour)
	oldest := newest.Add(-spans * time.Second / 4)
	for workspace, end := range map[string]time.Time{
		testWorkspaceID: newest, testOtherWorkspaceID: newest.Add(time.Hour),
	} {
		if err = db.Admin.Exec(t.Context(), "INSERT INTO "+db.Name+".otel_traces "+
			"(Timestamp, TraceId, SpanId, SpanKind, SpanAttributes, ResourceAttributes) "+
			"SELECT fromUnixTimestamp64Nano(?) - toIntervalMillisecond(number * 250), hex(number), '1', 'Client', "+
			"map('server.address', 'api'), ? FROM numbers(?) SETTINGS max_insert_threads = 1",
			end.UnixNano(), tenantAttributes(workspace, testEnvironmentID, testResourceID), spans); err != nil {
			t.Fatal(err)
		}
	}
	if err = db.Admin.Exec(t.Context(), "OPTIMIZE TABLE "+db.Name+".otel_traces FINAL"); err != nil {
		t.Fatal(err)
	}
	unlimited := uint64(10 * spans)
	line := []string{webCallsAPI}
	for _, tc := range []struct {
		name       string
		start, end time.Time
		limits     serviceMapLimits
		// shortest and longest bound the period read; both 0 when nothing is read.
		shortest, longest time.Duration
		lines             []string
	}{
		{
			"the whole range when it fits", oldest, newest, serviceMapLimits{unlimited, 0, unlimited, unlimited},
			newest.Sub(oldest), newest.Sub(oldest), line,
		},
		{
			"the newest slice when it does not", oldest, newest, serviceMapLimits{40_000, 0, unlimited, unlimited},
			time.Hour, 3 * time.Hour, line,
		},
		{
			"more than the budget when one second costs more", oldest, newest, serviceMapLimits{1, 0, unlimited, unlimited},
			time.Minute, time.Hour, line,
		},
		{"nothing when one second is over the ceiling", oldest, newest, serviceMapLimits{1, 0, 1, unlimited}, 0, 0, nil},
		{"nothing when the server stops the read", oldest, newest, serviceMapLimits{unlimited, 0, unlimited, 1}, 0, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, err := client.queryServiceMap(t.Context(), mapQuery(tc.start, tc.end), tc.limits)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(mapLines(response), tc.lines) {
				t.Errorf("lines = %v, want %v", mapLines(response), tc.lines)
			}
			if response.GetTooMuchTraffic() != (tc.longest == 0) {
				t.Fatalf("too much traffic = %v", response.GetTooMuchTraffic())
			}
			if tc.longest == 0 {
				if response.GetReadStartTime() != nil || response.GetReadEndTime() != nil {
					t.Fatalf(
						"period read = %v to %v, want none",
						response.GetReadStartTime(),
						response.GetReadEndTime(),
					)
				}
				return
			}
			read := response.GetReadEndTime().AsTime().Sub(response.GetReadStartTime().AsTime())
			if !response.GetReadEndTime().AsTime().Equal(tc.end) || read < tc.shortest || read > tc.longest {
				t.Errorf("read %v to %v, want %v to %v before %v",
					read, response.GetReadEndTime().AsTime(), tc.shortest, tc.longest, tc.end)
			}
		})
	}
}

// TestServiceMapReadsPastTheNewestPart stores 10,000 seconds of three resources calling each other in one
// part, and ten newer seconds of web calling api in another. The first part costs each resource at least
// one index block, more than the budget together.
func TestServiceMapReadsPastTheNewestPart(t *testing.T) {
	db := clickhousetest.New(t, "loco_obs_service_map_")
	if err := migrations.Up(t.Context(), migrations.Config{DSN: db.DSN, Database: db.Name}); err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(db.DSN, db.Name, testMaxConns, testQueryTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	const perSecond = 4
	noon := time.Now().UTC().Truncate(24 * time.Hour).Add(-12 * time.Hour)
	insert := func(caller, callee string, end time.Time, period time.Duration) {
		t.Helper()
		if err = db.Admin.Exec(
			t.Context(),
			"INSERT INTO "+db.Name+".otel_traces "+
				"(Timestamp, TraceId, SpanId, SpanKind, SpanAttributes, ResourceAttributes) "+
				"SELECT fromUnixTimestamp64Nano(?) - toIntervalMillisecond(number * 250), hex(number), ?, 'Client', "+
				"map('server.address', ?), ? FROM numbers(?) SETTINGS max_insert_threads = 1",
			end.UnixNano(),
			caller+end.String(),
			callee,
			tenantAttributes(testWorkspaceID, testEnvironmentID, mapResourceIDs[caller]),
			int(period.Seconds())*perSecond,
		); err != nil {
			t.Fatal(err)
		}
	}
	const older = 10_000 * time.Second
	insert(mapWeb, mapAPI, noon, older)
	insert(mapAPI, mapWorker, noon, older)
	insert(mapWorker, mapWeb, noon, older)
	for _, statement := range []string{"OPTIMIZE TABLE %s.otel_traces FINAL", "SYSTEM STOP MERGES %s.otel_traces"} {
		if err = db.Admin.Exec(t.Context(), fmt.Sprintf(statement, db.Name)); err != nil {
			t.Fatal(err)
		}
	}
	end := noon.Add(10 * time.Second)
	insert(mapWeb, mapAPI, end, 10*time.Second)
	limits := defaultServiceMapLimits
	limits.budget = 10_000
	response, err := client.queryServiceMap(t.Context(), mapQuery(noon.Add(-older), end), limits)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := mapLines(response), []string{"api>worker", webCallsAPI, "worker>web"}; !slices.Equal(got, want) {
		t.Errorf("lines = %v since %v, want %v", got, response.GetReadStartTime().AsTime(), want)
	}
}

func TestServiceMapSaysWhenAQueryRunsIntoALimit(t *testing.T) {
	q := mapQuery(time.Now().Add(-time.Hour), time.Now())
	const syntaxError = 62
	for _, tc := range []struct {
		name    string
		code    int
		timeout time.Duration
		limited bool
	}{
		{"rows", codeTooManyRequestRows, testQueryTimeout, true},
		{"time on the server", codeRequestTimeout, testQueryTimeout, true},
		{"memory", codeRequestMemoryLimit, testQueryTimeout, true},
		{"time before the server answers", syntaxError, time.Nanosecond, true},
		{"another error", syntaxError, testQueryTimeout, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dsn, _ := clickhousetest.Rejecting(t, tc.code, "REJECTED")
			client, err := NewClient(dsn, "default", testMaxConns, tc.timeout)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			response, err := client.QueryServiceMap(t.Context(), q)
			if (err == nil) != tc.limited || response.GetTooMuchTraffic() != tc.limited {
				t.Fatalf("response = %v, error = %v, want limited %v", response, err, tc.limited)
			}
		})
	}
}
