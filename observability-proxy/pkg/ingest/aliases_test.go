package ingest

import (
	"maps"
	"net/http"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
)

const (
	methodKey       = "http.request.method"
	legacyMethodKey = "http.method"
	shortMethodKey  = "method"
)

func TestExportedLogsCarryTheHTTPMethodAndStatusCodeUnderShortNames(t *testing.T) {
	for _, tc := range []struct {
		name     string
		existing map[string]string
		want     map[string]string
	}{
		{
			name:     "semantic convention attributes",
			existing: map[string]string{methodKey: http.MethodGet, "http.response.status_code": "200"},
			want: map[string]string{
				methodKey: http.MethodGet, "http.response.status_code": "200", shortMethodKey: http.MethodGet, "status_code": "200",
			},
		},
		{
			name:     "deprecated attributes",
			existing: map[string]string{legacyMethodKey: http.MethodPost, "http.status_code": "503"},
			want: map[string]string{
				legacyMethodKey: http.MethodPost, "http.status_code": "503", shortMethodKey: http.MethodPost, "status_code": "503",
			},
		},
		{
			name:     "the current name wins over the deprecated one",
			existing: map[string]string{methodKey: http.MethodPut, legacyMethodKey: http.MethodGet},
			want: map[string]string{
				methodKey: http.MethodPut, legacyMethodKey: http.MethodGet, shortMethodKey: http.MethodPut,
			},
		},
		{
			name:     "an attribute with the short name is kept",
			existing: map[string]string{methodKey: http.MethodGet, shortMethodKey: "custom"},
			want:     map[string]string{methodKey: http.MethodGet, shortMethodKey: "custom"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attributes := exportLog(t, tc.existing)
			if !maps.Equal(attributes, tc.want) {
				t.Fatalf("attributes = %v, want %v", attributes, tc.want)
			}
		})
	}
	t.Run("the value keeps its type", func(t *testing.T) {
		logs := plog.NewLogs()
		record := logs.ResourceLogs().AppendEmpty().ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		record.Attributes().PutInt("http.response.status_code", 404)
		normalizeLogs(logs)
		status, ok := record.Attributes().Get("status_code")
		if !ok || status.Type() != pcommon.ValueTypeInt || status.Int() != 404 {
			t.Fatalf("status_code = %v, want the integer 404", status.AsRaw())
		}
	})
}

// exportLog sends one log record through the HTTP export path and returns its attributes as stored.
func exportLog(t *testing.T, existing map[string]string) map[string]string {
	t.Helper()
	service, recorder, cp := newTestService(t, nil)
	logs := plog.NewLogs()
	resourceLogs := logs.ResourceLogs().AppendEmpty()
	resourceLogs.Resource().Attributes().PutStr(workspaceAttribute, testWorkspaceID)
	record := resourceLogs.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
	record.SetTimestamp(pcommon.NewTimestampFromTime(time.Now()))
	for key, value := range existing {
		record.Attributes().PutStr(key, value)
	}
	request, err := plogotlp.NewExportRequestFromLogs(logs).MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	if response := post(t, service, cp.bearer(), protobufContentType, "", request); response.Code != http.StatusOK {
		t.Fatalf("status = %d, body %q", response.Code, response.Body.String())
	}
	stored := recorder.received[0].ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
	attributes := map[string]string{}
	for key, value := range stored.Attributes().All() {
		attributes[key] = value.Str()
	}
	return attributes
}
