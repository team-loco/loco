package service

import (
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	chClient "github.com/team-loco/loco/internal/clickhouse"
	"github.com/team-loco/loco/internal/clickhouse/clickhousetest"
)

func TestTelemetryStatusReportsStorageMemoryFailureToSystemReaders(t *testing.T) {
	t.Parallel()
	f := newObservabilityFixture(t)
	endpoint, requests := clickhousetest.Rejecting(t, 241, "MEMORY_LIMIT_EXCEEDED")
	storage, err := chClient.NewClient(endpoint, unreachableClickHouseDB, 1, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(storage.Close)
	client := f.client(t, storage)
	for _, caller := range []string{workspaceReader, orgReader, resourceReader, stranger} {
		_, err = client.GetTelemetryStatus(callerContext(t, caller), &observabilityv1.GetTelemetryStatusRequest{})
		if connect.CodeOf(err) != connect.CodePermissionDenied {
			t.Fatalf("%s: %v", caller, err)
		}
	}
	if requests.Load() != 0 {
		t.Fatalf("unauthorized callers probed storage %d times", requests.Load())
	}
	for _, caller := range []string{systemReader, systemAdmin} {
		response, callErr := client.GetTelemetryStatus(
			callerContext(t, caller),
			&observabilityv1.GetTelemetryStatusRequest{},
		)
		if callErr != nil {
			t.Fatal(callErr)
		}
		if response.GetAvailable() || response.GetStorageErrorCode() != 241 ||
			!strings.Contains(response.GetMessage(), "MEMORY_LIMIT_EXCEEDED") {
			t.Fatalf("storage failure not reported: %v", response)
		}
		if response.GetCheckedAt() == nil || !response.GetCheckedAt().IsValid() {
			t.Fatalf("missing check time: %v", response)
		}
	}
	if requests.Load() == 0 {
		t.Fatal("health check did not execute a storage query")
	}
}

func TestTelemetryStatusReportsMissingStorageAfterAuthorization(t *testing.T) {
	t.Parallel()
	f := newObservabilityFixture(t)
	client := f.client(t, nil)
	response, err := client.GetTelemetryStatus(
		callerContext(t, systemReader),
		&observabilityv1.GetTelemetryStatusRequest{},
	)
	if err != nil || response.GetAvailable() || response.GetMessage() != "Telemetry storage is not configured." {
		t.Fatalf("unconfigured status = %v, %v", response, err)
	}
	_, err = client.GetTelemetryStatus(t.Context(), &observabilityv1.GetTelemetryStatusRequest{})
	if connect.CodeOf(err) != connect.CodeUnauthenticated {
		t.Fatalf("unsigned caller: %v", err)
	}
}

func TestTelemetryStatusChecksRealStorage(t *testing.T) {
	t.Parallel()
	f := newObservabilityFixture(t)
	client := f.client(t, newTestClickHouse(t))
	response, err := client.GetTelemetryStatus(
		callerContext(t, systemReader),
		&observabilityv1.GetTelemetryStatusRequest{},
	)
	if err != nil || !response.GetAvailable() || response.GetStorageErrorCode() != 0 {
		t.Fatalf("healthy storage status = %v, %v", response, err)
	}
}
