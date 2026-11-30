package telemetry

import (
	"testing"

	"connectrpc.com/connect/v2"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	tokenv1 "github.com/team-loco/loco/gen/go/loco/token/v1"
)

func TestTelemetryStorageStatus(t *testing.T) {
	t.Parallel()
	status, err := p.Admin.Observability.GetTelemetryStatus(t.Context(), &observabilityv1.GetTelemetryStatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if !status.GetAvailable() || status.GetCheckedAt() == nil {
		t.Fatalf("system storage check = %v", status)
	}
	workspace := p.NewTenant(t)
	reader := p.Clients(workspace.MintToken(t, "storage-status-reader", tokenv1.Scope_SCOPE_READ))
	_, err = reader.Observability.GetTelemetryStatus(t.Context(), &observabilityv1.GetTelemetryStatusRequest{})
	if connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("workspace reader storage access = %v", err)
	}
}
