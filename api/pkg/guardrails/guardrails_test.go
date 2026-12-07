package guardrails

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"buf.build/go/protovalidate"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
)

const (
	testWorkspaceID          = "01a11886-e710-7fc9-a6e9-5e0c367f2cd0"
	testEnvironmentID        = "66666666-7777-8888-9999-000000000000"
	testWorkspaceAggregation = "max"
	avgAggregation           = "avg"
	testTracePageSize        = 200
	malformedID              = "invalid"
)

var errProtoRule = errors.New("proto rule")

// validated mirrors the query server: the validation interceptor checks the proto rules
// before a handler runs the guardrail.
func validated(req proto.Message, guardrail func() error) error {
	if err := protovalidate.Validate(req); err != nil {
		return errors.Join(errProtoRule, err)
	}
	return guardrail()
}

func tailRequest(now time.Time, change func(*observabilityv1.TailLogsRequest)) error {
	req := &observabilityv1.TailLogsRequest{WorkspaceId: testWorkspaceID}
	change(req)
	return validated(
		req,
		func() error { return ValidateTailRequest(req, now) },
	)
}

func TestValidateTailRequestChecksStartTime(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	since := func(at *timestamppb.Timestamp) func(*observabilityv1.TailLogsRequest) {
		return func(r *observabilityv1.TailLogsRequest) { r.StartTime = at }
	}

	if err := tailRequest(now, since(timestamppb.New(now.Add(-time.Minute)))); err != nil {
		t.Errorf("start_time a minute ago rejected: %v", err)
	}
	if err := tailRequest(now, since(nil)); err != nil {
		t.Errorf("no start_time rejected: %v", err)
	}
	future := timestamppb.New(now.Add(time.Minute))
	if err := tailRequest(now, since(future)); !errors.Is(err, errStartInFuture) {
		t.Errorf("start_time in the future = %v, want errStartInFuture", err)
	}
}

func TestValidateListTracesRequest(t *testing.T) {
	now := time.Date(2026, time.October, 14, 0, 0, 0, 1, time.UTC)
	cases := []struct {
		name   string
		change func(*observabilityv1.ListTracesRequest)
		valid  bool
	}{
		{name: "valid", valid: true},
		{name: "empty workspace", change: func(r *observabilityv1.ListTracesRequest) { r.Scope.WorkspaceId = "" }},
		{
			name:   "invalid workspace",
			change: func(r *observabilityv1.ListTracesRequest) { r.Scope.WorkspaceId = malformedID },
		},
		{
			name:   "invalid resource",
			change: func(r *observabilityv1.ListTracesRequest) { r.Scope.ResourceIds = []string{malformedID} },
		},
		{
			name:   "invalid environment",
			change: func(r *observabilityv1.ListTracesRequest) { r.Scope.EnvironmentId = malformedID },
		},
		{
			name:   "invalid trace selector",
			change: func(r *observabilityv1.ListTracesRequest) { r.Scope.TraceIds = []string{malformedID} },
		},
		{name: "attribute columns without trace selectors", change: func(r *observabilityv1.ListTracesRequest) {
			r.AttributeKeys = []string{"http.method"}
		}},
		{name: "attribute names without trace selectors", change: func(r *observabilityv1.ListTracesRequest) {
			r.IncludeAttributeKeys = true
		}},
		{name: "attribute columns of selected traces", valid: true, change: func(r *observabilityv1.ListTracesRequest) {
			r.Scope.TraceIds = []string{strings.Repeat("a", 32)}
			r.AttributeKeys = []string{"http.method"}
			r.IncludeAttributeKeys = true
		}},
		{name: "duplicate trace selectors", change: func(r *observabilityv1.ListTracesRequest) {
			r.Scope.TraceIds = []string{strings.Repeat("a", 32), strings.Repeat("a", 32)}
		}},
		{name: "maximum trace selectors", valid: true, change: func(r *observabilityv1.ListTracesRequest) {
			for i := range 200 {
				r.Scope.TraceIds = append(r.Scope.TraceIds, fmt.Sprintf("%032x", i))
			}
		}},
		{name: "excessive trace selectors", change: func(r *observabilityv1.ListTracesRequest) {
			for i := range 201 {
				r.Scope.TraceIds = append(r.Scope.TraceIds, fmt.Sprintf("%032x", i))
			}
		}},
		{name: "missing start", change: func(r *observabilityv1.ListTracesRequest) { r.StartTime = nil }},
		{name: "missing end", change: func(r *observabilityv1.ListTracesRequest) { r.EndTime = nil }},
		{
			name:   "invalid timestamp",
			change: func(r *observabilityv1.ListTracesRequest) { r.StartTime = &timestamppb.Timestamp{Nanos: -1} },
		},
		{name: "unrepresentable nanoseconds", change: func(r *observabilityv1.ListTracesRequest) {
			r.StartTime = timestamppb.New(time.Date(2500, time.January, 1, 0, 0, 0, 0, time.UTC))
			r.EndTime = r.GetStartTime()
		}},
		{
			name:   "reversed range",
			change: func(r *observabilityv1.ListTracesRequest) { r.StartTime = timestamppb.New(now.Add(time.Second)) },
		},
		{
			name:   "equal timestamps",
			valid:  true,
			change: func(r *observabilityv1.ListTracesRequest) { r.StartTime = r.GetEndTime() },
		},
		{name: "negative page size", change: func(r *observabilityv1.ListTracesRequest) { r.PageSize = -1 }},
		{
			name:   "excessive page size",
			change: func(r *observabilityv1.ListTracesRequest) { r.PageSize = testTracePageSize + 1 },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := &observabilityv1.ListTracesRequest{
				Scope:     &observabilityv1.TraceScope{WorkspaceId: testWorkspaceID},
				StartTime: timestamppb.New(now.Add(-time.Hour)),
				EndTime:   timestamppb.New(now),
			}
			if tc.change != nil {
				tc.change(req)
			}
			err := validated(req, func() error { return ValidateListTracesRequest(req) })
			if (err == nil) != tc.valid {
				t.Fatalf("validation = %v, valid = %v", err, tc.valid)
			}
		})
	}
}

func validateEveryQuery(workspace, environment string, resources []string) map[string]error {
	now := time.Now()
	start := timestamppb.New(now.Add(-time.Minute))
	end := timestamppb.New(now)
	logs := &observabilityv1.QueryLogsRequest{
		WorkspaceId: workspace, EnvironmentId: environment, ResourceIds: resources, StartTime: start, EndTime: end,
	}
	tail := &observabilityv1.TailLogsRequest{WorkspaceId: workspace, EnvironmentId: environment, ResourceIds: resources}
	metrics := &observabilityv1.QueryMetricsRequest{
		WorkspaceId: workspace, EnvironmentId: environment, ResourceIds: resources, StartTime: start, EndTime: end,
		MetricName: "m", IntervalSeconds: 1, Aggregation: testWorkspaceAggregation,
	}
	traces := &observabilityv1.ListTracesRequest{
		Scope: &observabilityv1.TraceScope{
			WorkspaceId:   workspace,
			EnvironmentId: environment,
			ResourceIds:   resources,
		},
		StartTime: start,
		EndTime:   end,
	}
	getTrace := &observabilityv1.GetTraceRequest{Scope: traces.GetScope(), TraceId: "0123456789abcdef0123456789abcdef"}
	return map[string]error{
		"logs":      validated(logs, func() error { return ValidateLogsRequest(logs) }),
		"tail":      validated(tail, func() error { return ValidateTailRequest(tail, now) }),
		"metrics":   validated(metrics, func() error { return ValidateMetricsRequest(metrics) }),
		"traces":    validated(traces, func() error { return ValidateListTracesRequest(traces) }),
		"get trace": validated(getTrace, func() error { return ValidateTraceScope(getTrace.GetScope()) }),
	}
}

func TestEveryTenantQueryRequiresCanonicalUUIDScope(t *testing.T) {
	uppercase := strings.ToUpper(testWorkspaceID)
	scopes := map[string]struct {
		workspace, environment string
		resources              []string
		want                   error
	}{
		"valid": {
			workspace:   testWorkspaceID,
			environment: testEnvironmentID,
			resources:   []string{testWorkspaceID},
		},
		"missing workspace":     {want: errProtoRule},
		"non-UUID workspace":    {workspace: "workspace", want: errProtoRule},
		"non-UUID environment":  {workspace: testWorkspaceID, environment: "environment", want: errProtoRule},
		"non-UUID resource":     {workspace: testWorkspaceID, resources: []string{"resource"}, want: errProtoRule},
		"braced workspace":      {workspace: "{" + testWorkspaceID + "}", want: errProtoRule},
		"uppercase workspace":   {workspace: uppercase, want: errNonCanonicalID},
		"uppercase environment": {workspace: testWorkspaceID, environment: uppercase, want: errNonCanonicalID},
		"uppercase resource":    {workspace: testWorkspaceID, resources: []string{uppercase}, want: errNonCanonicalID},
	}
	for name, scope := range scopes {
		for request, err := range validateEveryQuery(scope.workspace, scope.environment, scope.resources) {
			if scope.want == nil && err != nil || scope.want != nil && !errors.Is(err, scope.want) {
				t.Errorf("%s with %s = %v, want %v", request, name, err, scope.want)
			}
		}
	}
}

func TestPodGroupingNeedsExactlyOneResource(t *testing.T) {
	now := time.Now()
	resource := "01a11886-e710-7fc9-a6e9-5e0c367f2cd1"
	other := "01a11886-e710-7fc9-a6e9-5e0c367f2cd2"
	for name, tc := range map[string]struct {
		resources []string
		want      error
	}{
		"one resource":  {resources: []string{resource}},
		"no resource":   {want: errProtoRule},
		"two resources": {resources: []string{resource, other}, want: errProtoRule},
	} {
		t.Run(name, func(t *testing.T) {
			req := &observabilityv1.QueryMetricsRequest{
				WorkspaceId: testWorkspaceID, ResourceIds: tc.resources,
				StartTime: timestamppb.New(now.Add(-time.Minute)), EndTime: timestamppb.New(now),
				MetricName: "k8s.pod.cpu.usage", IntervalSeconds: 60, Aggregation: avgAggregation, ByPod: true,
			}
			err := validated(req, func() error { return ValidateMetricsRequest(req) })
			if !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
				t.Fatalf("validation = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestPodLimitMetricsExcludeSumPodsRateAndSum(t *testing.T) {
	const cpu, memory = "k8s.pod.cpu.limit.utilization", "k8s.pod.memory.limit.utilization"
	const limit = "k8s.pod.cpu.limit.current"
	now := time.Now()
	for name, tc := range map[string]struct {
		metric, aggregation string
		sumPods             bool
		want                error
	}{
		"cpu max":          {metric: cpu, aggregation: testWorkspaceAggregation},
		"memory avg":       {metric: memory, aggregation: avgAggregation},
		"cpu summed":       {metric: cpu, aggregation: avgAggregation, sumPods: true, want: errPodLimitMetric},
		"memory rate":      {metric: memory, aggregation: "rate", want: errPodLimitMetric},
		"limit max":        {metric: limit, aggregation: testWorkspaceAggregation},
		"limit summed":     {metric: limit, aggregation: avgAggregation, sumPods: true, want: errPodLimitMetric},
		"limit sum":        {metric: limit, aggregation: "sum", want: errPodLimitMetric},
		"cpu usage summed": {metric: "k8s.pod.cpu.usage", aggregation: avgAggregation, sumPods: true},
		"network io rate":  {metric: "k8s.pod.network.io", aggregation: "rate"},
	} {
		t.Run(name, func(t *testing.T) {
			req := &observabilityv1.QueryMetricsRequest{
				WorkspaceId: testWorkspaceID,
				StartTime:   timestamppb.New(now.Add(-time.Minute)), EndTime: timestamppb.New(now),
				MetricName: tc.metric, IntervalSeconds: 60, Aggregation: tc.aggregation, SumPods: tc.sumPods,
			}
			err := validated(req, func() error { return ValidateMetricsRequest(req) })
			if !errors.Is(err, tc.want) || (tc.want == nil) != (err == nil) {
				t.Fatalf("validation = %v, want %v", err, tc.want)
			}
		})
	}
}
