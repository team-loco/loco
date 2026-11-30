package service

import (
	"context"
	"errors"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
)

// GetTelemetryStatus remains readable when stored telemetry cannot be queried.
func (s *ObservabilityServer) GetTelemetryStatus(
	ctx context.Context,
	_ *observabilityv1.GetTelemetryStatusRequest,
) (*observabilityv1.GetTelemetryStatusResponse, error) {
	principal, err := principalFrom(ctx)
	if err != nil {
		return nil, err
	}
	if err = s.authorizeSystemRead(ctx, principal.Scopes, "", nil); err != nil {
		return nil, err
	}
	response := &observabilityv1.GetTelemetryStatusResponse{Message: "Telemetry storage is not configured."}
	if s.clickhouse != nil {
		err = s.clickhouse.CheckStorage(ctx)
		response.Available = err == nil
		response.Message = "ClickHouse is accepting queries."
		if err != nil {
			response.Message = "ClickHouse did not answer the storage health query."
			if exception, ok := errors.AsType[*clickhouse.Exception](err); ok {
				response.StorageErrorCode = exception.Code
				// Only system readers can see the storage server's diagnostic, never ordinary workspace readers.
				response.Message = exception.Message
			}
		}
	}
	response.CheckedAt = timestamppb.New(time.Now())
	return response, nil
}
