// Package guardrails holds the request rules the proto definitions cannot express. The query
// server's validation interceptor enforces the proto rules first.
package guardrails

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/internal/clickhouse"
)

var (
	errNonCanonicalID = errors.New("IDs must be lowercase UUIDs")
	errStartInFuture  = errors.New("start_time is in the future")
	errTimestampRange = errors.New("timestamp is outside nanosecond precision range")
	errTooManyBuckets = errors.New("time range holds too many buckets")
	errPodLimitMetric = errors.New("pod limit metrics exclude sum_pods, rate and sum")
)

// Limits bounds what one query may ask for.
type Limits struct {
	DefaultLimit int32
	MaxLimit     int32
	MaxBuckets   int32
}

// ValidateLogsRequest validates the query parameters for a logs request.
func ValidateLogsRequest(req *observabilityv1.QueryLogsRequest) error {
	if err := ValidateScope(req.GetScope()); err != nil {
		return err
	}
	return validateQueryTimeRange(req.GetParams().GetStartTime(), req.GetParams().GetEndTime())
}

func ValidateLogBucketsRequest(req *observabilityv1.QueryLogBucketsRequest, limits Limits) error {
	if err := ValidateScope(req.GetScope()); err != nil {
		return err
	}
	params := req.GetParams()
	return validateBuckets(params.GetStartTime(), params.GetEndTime(), params.GetIntervalSeconds(), limits)
}

// ValidateMetricsRequest validates the query parameters for a metrics request.
func ValidateMetricsRequest(req *observabilityv1.QueryMetricsRequest) error {
	if err := ValidateScope(req.GetScope()); err != nil {
		return err
	}
	params := req.GetParams()
	agg := params.GetAggregation()
	perSampleTotal := params.GetSumPods() || slices.Contains([]string{"rate", "increase", "sum"}, agg)
	if perSampleTotal && clickhouse.IsPodLimitMetric(params.GetMetricName()) {
		return fmt.Errorf("%w: %s", errPodLimitMetric, params.GetMetricName())
	}
	return validateQueryTimeRange(params.GetStartTime(), params.GetEndTime())
}

func ValidateRequestMetricsRequest(req *observabilityv1.QueryRequestMetricsRequest, limits Limits) error {
	if err := validateCanonicalIDs(
		req.GetWorkspaceId(),
		req.GetEnvironmentId(),
		req.GetResourceIds(),
	); err != nil {
		return err
	}
	return validateBuckets(req.GetStartTime(), req.GetEndTime(), req.GetIntervalSeconds(), limits)
}

// ValidateTail validates a live tail's scope and start.
func ValidateTail(scope *observabilityv1.Scope, start *timestamppb.Timestamp, now time.Time) error {
	if err := ValidateScope(scope); err != nil {
		return err
	}
	if start != nil && start.AsTime().After(now) {
		return errStartInFuture
	}
	return nil
}

func ValidateScope(scope *observabilityv1.Scope) error {
	return validateCanonicalIDs(scope.GetWorkspaceId(), scope.GetEnvironmentId(), scope.GetResourceIds())
}

func ValidateListTracesRequest(req *observabilityv1.ListTracesRequest) error {
	if err := ValidateScope(req.GetScope()); err != nil {
		return err
	}
	return validateQueryTimeRange(req.GetParams().GetStartTime(), req.GetParams().GetEndTime())
}

// ValidateTraceBucketsRequest also bounds the number of buckets the range spans.
func ValidateTraceBucketsRequest(req *observabilityv1.QueryTraceBucketsRequest, limits Limits) error {
	if err := ValidateScope(req.GetScope()); err != nil {
		return err
	}
	params := req.GetParams()
	return validateBuckets(params.GetStartTime(), params.GetEndTime(), params.GetIntervalSeconds(), limits)
}

func ValidateServiceMapRequest(req *observabilityv1.QueryServiceMapRequest) error {
	if err := ValidateScope(req.GetScope()); err != nil {
		return err
	}
	return validateQueryTimeRange(req.GetStartTime(), req.GetEndTime())
}

// validateBuckets checks the range and that it spans at most the bucket limit.
func validateBuckets(start, end *timestamppb.Timestamp, intervalSeconds int32, limits Limits) error {
	if err := validateQueryTimeRange(start, end); err != nil {
		return err
	}
	buckets := clickhouse.BucketCount(start.AsTime(), end.AsTime(), intervalSeconds)
	if buckets > int64(limits.MaxBuckets) {
		return fmt.Errorf("%w: %d, at most %d", errTooManyBuckets, buckets, limits.MaxBuckets)
	}
	return nil
}

// ClampLimit ensures the limit is within bounds.
func ClampLimit(requested int32, limits Limits) int32 {
	if requested <= 0 {
		return limits.DefaultLimit
	}
	if requested > limits.MaxLimit {
		return limits.MaxLimit
	}
	return requested
}

// validateCanonicalIDs rejects uppercase IDs. The proto uuid rule accepts them, but ClickHouse
// stores the lowercase form, so an uppercase ID would pass the permission check and match nothing.
func validateCanonicalIDs(workspaceID, environmentID string, resourceIDs []string) error {
	for _, id := range append([]string{workspaceID, environmentID}, resourceIDs...) {
		if id != strings.ToLower(id) {
			return errNonCanonicalID
		}
	}
	return nil
}

func validateQueryTimeRange(startTimestamp, endTimestamp *timestamppb.Timestamp) error {
	if err := startTimestamp.CheckValid(); err != nil {
		return err
	}
	if err := endTimestamp.CheckValid(); err != nil {
		return err
	}
	start := startTimestamp.AsTime()
	end := endTimestamp.AsTime()
	if !time.Unix(0, start.UnixNano()).Equal(start) || !time.Unix(0, end.UnixNano()).Equal(end) {
		return errTimestampRange
	}
	return nil
}
