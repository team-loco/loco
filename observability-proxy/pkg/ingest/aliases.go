package ingest

import (
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
)

// normalizeLogs copies the HTTP method and status code of each record to method and status_code.
func normalizeLogs(logs plog.Logs) {
	for _, resourceLogs := range logs.ResourceLogs().All() {
		for _, scopeLogs := range resourceLogs.ScopeLogs().All() {
			for _, record := range scopeLogs.LogRecords().All() {
				attributes := record.Attributes()
				aliasAttribute(attributes, "method", "http.request.method", "http.method")
				aliasAttribute(attributes, "status_code", "http.response.status_code", "http.status_code")
			}
		}
	}
}

// aliasAttribute copies the first of sources the record has to alias, unless alias is already set.
func aliasAttribute(attributes pcommon.Map, alias string, sources ...string) {
	if _, exists := attributes.Get(alias); exists {
		return
	}
	for _, source := range sources {
		if value, ok := attributes.Get(source); ok {
			value.CopyTo(attributes.PutEmpty(alias))
			return
		}
	}
}
