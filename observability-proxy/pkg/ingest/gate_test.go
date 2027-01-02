package ingest

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/plog/plogotlp"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"

	ingestv1 "github.com/team-loco/loco/gen/go/loco/ingest/v1"
	"github.com/team-loco/loco/internal/bearer"
	"github.com/team-loco/loco/internal/ingesttoken"
	"github.com/team-loco/loco/internal/ingesttoken/ingesttest"
)

const (
	testRemovedWorkspaceID = "33333333-4444-5555-6666-777777777777"
	testNeverPlacedID      = "44444444-5555-6666-7777-888888888888"
	testForeignAudience    = "loco-api"
	testForgedClusterID    = "forged-cluster"
)

func signedWith(t *testing.T, key ingesttest.Signer, audience string, issuedAt time.Time) string {
	t.Helper()
	signingKey := jose.SigningKey{Algorithm: jose.EdDSA, Key: jose.JSONWebKey{Key: key.Key, KeyID: key.ID}}
	signer, err := jose.NewSigner(signingKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	claims := jwt.Claims{
		Subject:  testClusterID,
		Audience: jwt.Audience{audience},
		IssuedAt: jwt.NewNumericDate(issuedAt),
		Expiry:   jwt.NewNumericDate(issuedAt.Add(testTokenLifetime)),
		ID:       rand.Text(),
	}
	token, err := jwt.Signed(signer).Claims(claims).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestHTTPAuthStatusMapping(t *testing.T) {
	expired := time.Now().Add(-2 * testTokenLifetime)
	for _, test := range []struct {
		name          string
		authorization func(*controlPlane) string
		setup         func(*ingesttest.State)
		wantHTTP      int
		wantCode      codes.Code
	}{
		{
			name:          "missing token",
			authorization: func(*controlPlane) string { return "" },
			wantHTTP:      http.StatusUnauthorized, wantCode: codes.Unauthenticated,
		},
		{
			name:          "not a bearer token",
			authorization: func(cp *controlPlane) string { return "Basic " + cp.token(time.Now()) },
			wantHTTP:      http.StatusUnauthorized, wantCode: codes.Unauthenticated,
		},
		{
			name: "forged signature",
			authorization: func(cp *controlPlane) string {
				forger := newSigningKey(cp.t, testCurrentKeyID)
				return bearer.Header(signedWith(cp.t, forger, ingesttoken.Audience, time.Now()))
			},
			wantHTTP: http.StatusUnauthorized, wantCode: codes.Unauthenticated,
		},
		{
			name: "wrong audience",
			authorization: func(cp *controlPlane) string {
				return bearer.Header(signedWith(cp.t, cp.SigningKey(), testForeignAudience, time.Now()))
			},
			wantHTTP: http.StatusUnauthorized, wantCode: codes.Unauthenticated,
		},
		{
			name: "expired with a wrong audience",
			authorization: func(cp *controlPlane) string {
				return bearer.Header(signedWith(cp.t, cp.SigningKey(), testForeignAudience, expired))
			},
			wantHTTP: http.StatusUnauthorized, wantCode: codes.Unauthenticated,
		},
		{
			name: "expired",
			authorization: func(cp *controlPlane) string {
				return bearer.Header(cp.token(expired))
			},
			wantHTTP: http.StatusServiceUnavailable, wantCode: codes.Unavailable,
		},
		{
			name:          "revoked cluster",
			authorization: func(cp *controlPlane) string { return cp.bearer() },
			setup:         func(s *ingesttest.State) { s.Revoked = true },
			wantHTTP:      http.StatusForbidden, wantCode: codes.PermissionDenied,
		},
		{
			name:          "control plane unavailable",
			authorization: func(cp *controlPlane) string { return cp.bearer() },
			setup:         func(s *ingesttest.State) { s.Outage = true },
			wantHTTP:      http.StatusServiceUnavailable, wantCode: codes.Unavailable,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, recorder, cp := newTestService(t, nil)
			if test.setup != nil {
				cp.Update(test.setup)
			}
			response := post(t, service, test.authorization(cp), protobufContentType, "", protoBody(t))
			if response.Code != test.wantHTTP {
				t.Fatalf("status = %d, want %d (%s)", response.Code, test.wantHTTP, response.Body.String())
			}
			message := decodeStatus(t, response)
			if codes.Code(message.GetCode()) != test.wantCode {
				t.Fatalf("status code = %s, want %s", codes.Code(message.GetCode()), test.wantCode)
			}
			retryAfter := response.Header().Get(retryAfterHeader)
			if test.wantHTTP != http.StatusServiceUnavailable {
				if retryAfter != "" {
					t.Fatalf("Retry-After = %q, want none", retryAfter)
				}
			} else {
				seconds, err := strconv.Atoi(retryAfter)
				wait := time.Duration(seconds) * time.Second
				if err != nil || !allowedRetryWait(wait) {
					t.Fatalf("Retry-After = %q, want %s to %s", retryAfter, testRetryAfter/2, testRetryAfter)
				}
				var info errdetails.RetryInfo
				if details := message.GetDetails(); len(details) != 1 || details[0].UnmarshalTo(&info) != nil ||
					info.GetRetryDelay().AsDuration() != wait {
					t.Fatalf("details = %v, want the %s wait of Retry-After", details, wait)
				}
			}
			if len(recorder.received) != 0 {
				t.Fatalf("consumer received %d requests, want none", len(recorder.received))
			}
		})
	}
}

func allowedRetryWait(wait time.Duration) bool {
	return wait >= testRetryAfter/2 && wait <= testRetryAfter
}

func TestAnUnknownKeyIsRetryableUntilTheJWKSRefresh(t *testing.T) {
	cp := newPlacedControlPlane(t)
	gate := cp.gate()
	gate.cfg.JWKSRefreshInterval = time.Hour
	ctx := t.Context()
	if _, err := gate.Admit(ctx, cp.bearer()); err != nil {
		t.Fatal(err)
	}
	rotated := newSigningKey(t, testRotatedKeyID)
	cp.Update(func(s *ingesttest.State) { s.Keys = append([]ingesttest.Signer{rotated}, s.Keys...) })
	ageKeys(gate, 2*time.Hour)
	if _, err := gate.Admit(ctx, cp.bearer()); err != nil {
		t.Fatalf("token from the rotated key: %v", err)
	}
	unpublished := newSigningKey(t, "unpublished")
	_, err := gate.Admit(ctx, bearer.Header(signedWith(t, unpublished, ingesttoken.Audience, time.Now())))
	if !strings.Contains(err.Error(), ErrAuthUnavailable.Error()) {
		t.Fatalf("unknown key within the refresh interval = %v, want a retryable failure", err)
	}
	if _, jwks := cp.Calls(); jwks != 2 {
		t.Fatalf("JWKS fetched %d times, want 2", jwks)
	}
	ageKeys(gate, 2*time.Hour)
	_, err = gate.Admit(ctx, bearer.Header(signedWith(t, unpublished, ingesttoken.Audience, time.Now())))
	if !strings.Contains(err.Error(), ErrUnauthenticated.Error()) {
		t.Fatalf("unknown key after a refresh = %v, want unauthenticated", err)
	}
}

type tenancyCase struct {
	workspaceID string
	at          time.Time
	accepted    bool
}

func tenancyCases(now time.Time) []tenancyCase {
	return []tenancyCase{
		{workspaceID: testWorkspaceID, at: now, accepted: true},
		{workspaceID: testWorkspaceID, at: now.Add(-testPlacedFor - testClockSkew/2), accepted: true},
		{workspaceID: testWorkspaceID, at: now.Add(-testPlacedFor - 2*testClockSkew)},
		{workspaceID: testRemovedWorkspaceID, at: now.Add(-testPlacedFor / 2), accepted: true},
		{workspaceID: testRemovedWorkspaceID, at: now},
		{workspaceID: testOtherWorkspaceID, at: now},
		{at: now, accepted: true},
	}
}

const (
	wantRejected  = 3
	wantAccepted  = 4
	wantNotPlaced = 1
	wantOutside   = 2
)

func tenancyControlPlane(t *testing.T, now time.Time) *controlPlane {
	t.Helper()
	cp := newControlPlane(t)
	cp.Place(testWorkspaceID, now.Add(-testPlacedFor), time.Time{})
	cp.Place(testRemovedWorkspaceID, now.Add(-testPlacedFor), now.Add(-testPlacedFor/4))
	return cp
}

func tagWorkspace(resource pcommon.Resource, workspaceID string) {
	resource.Attributes().PutStr(clusterAttribute, testForgedClusterID)
	if workspaceID != "" {
		resource.Attributes().PutStr(workspaceAttribute, workspaceID)
	}
}

func tenancyLogs(now time.Time) plog.Logs {
	logs := plog.NewLogs()
	for _, c := range tenancyCases(now) {
		resourceLogs := logs.ResourceLogs().AppendEmpty()
		tagWorkspace(resourceLogs.Resource(), c.workspaceID)
		record := resourceLogs.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty()
		record.SetObservedTimestamp(pcommon.NewTimestampFromTime(c.at))
		record.Body().SetStr(strconv.FormatBool(c.accepted))
	}
	return logs
}

func tenancyTraces(now time.Time) ptrace.Traces {
	traces := ptrace.NewTraces()
	resourceSpans := traces.ResourceSpans()
	for _, c := range tenancyCases(now) {
		spans := resourceSpans.AppendEmpty()
		tagWorkspace(spans.Resource(), c.workspaceID)
		span := spans.ScopeSpans().AppendEmpty().Spans().AppendEmpty()
		span.SetStartTimestamp(pcommon.NewTimestampFromTime(c.at))
		span.SetName(strconv.FormatBool(c.accepted))
	}
	return traces
}

func tenancyMetrics(now time.Time) pmetric.Metrics {
	metrics := pmetric.NewMetrics()
	byWorkspace := map[string]pmetric.MetricSlice{}
	for _, c := range tenancyCases(now) {
		slice, ok := byWorkspace[c.workspaceID]
		if !ok {
			resourceMetrics := metrics.ResourceMetrics().AppendEmpty()
			tagWorkspace(resourceMetrics.Resource(), c.workspaceID)
			slice = resourceMetrics.ScopeMetrics().AppendEmpty().Metrics()
			byWorkspace[c.workspaceID] = slice
		}
		metric := slice.AppendEmpty()
		metric.SetName(strconv.FormatBool(c.accepted))
		point := metric.SetEmptyHistogram().DataPoints().AppendEmpty()
		point.SetTimestamp(pcommon.NewTimestampFromTime(c.at))
		gauge := slice.AppendEmpty()
		gauge.SetName(strconv.FormatBool(c.accepted))
		gaugePoint := gauge.SetEmptyGauge().DataPoints().AppendEmpty()
		gaugePoint.SetTimestamp(pcommon.NewTimestampFromTime(c.at))
	}
	return metrics
}

type capturingConsumers struct {
	logs    []plog.Logs
	traces  []ptrace.Traces
	metrics []pmetric.Metrics
}

func (c *capturingConsumers) consumers(t *testing.T) Consumers {
	t.Helper()
	logs, err := consumer.NewLogs(func(_ context.Context, l plog.Logs) error {
		c.logs = append(c.logs, l)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	traces, err := consumer.NewTraces(func(_ context.Context, tr ptrace.Traces) error {
		c.traces = append(c.traces, tr)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	metrics, err := consumer.NewMetrics(func(_ context.Context, m pmetric.Metrics) error {
		c.metrics = append(c.metrics, m)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return Consumers{Logs: logs, Traces: traces, Metrics: metrics}
}

func requireClusterStamp(t *testing.T, resource pcommon.Resource) {
	t.Helper()
	value, ok := resource.Attributes().Get(clusterAttribute)
	if !ok || value.Str() != testClusterID {
		t.Fatalf(
			"%s = %v, want the token's cluster %s over the client's value",
			clusterAttribute,
			value.AsRaw(),
			testClusterID,
		)
	}
}

// requireWorkspaceClusterRemoved checks a workspace's log or span resource drops the cluster the client sent and a
// resource outside every workspace carries the token's cluster.
func requireWorkspaceClusterRemoved(t *testing.T, resource pcommon.Resource) {
	t.Helper()
	if workspaceOf(resource) == "" {
		requireClusterStamp(t, resource)
		return
	}
	if value, ok := resource.Attributes().Get(clusterAttribute); ok {
		t.Fatalf("workspace resource has %s = %v, want none", clusterAttribute, value.AsRaw())
	}
}

func requireRejectionMetrics(t *testing.T, reader *sdkmetric.ManualReader, factor int) {
	t.Helper()
	for reason, want := range map[verdict]int{
		rejectNotPlaced:       wantNotPlaced,
		rejectOutsideOfWindow: wantOutside,
	} {
		got := counterValue(t, reader, rejectedMetric, senderKey.String(testClusterID),
			attribute.String(reasonKey, string(reason)))
		if got != int64(want*factor) {
			t.Errorf("%s{%s} = %d, want %d", rejectedMetric, reason, got, want*factor)
		}
	}
}

func requireRejectionMessage(t *testing.T, message string) {
	t.Helper()
	for _, part := range []string{
		string(rejectNotPlaced) + "=1",
		string(rejectOutsideOfWindow) + "=2",
	} {
		if !strings.Contains(message, part) {
			t.Fatalf("partial success message %q lacks %q", message, part)
		}
	}
}

func TestAPlacementAnswerOverTheDefaultMessageLimitAdmitsItsWorkspaces(t *testing.T) {
	cp := newControlPlane(t)
	placed := time.Now().Add(-time.Hour)
	for range 10_000 {
		cp.Place(uuid.NewString(), placed, time.Time{},
			uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString())
	}
	cp.Update(func(s *ingesttest.State) {
		answer := &ingestv1.ListPlacementWindowsResponse{Windows: s.Windows, ResourceWorkspaces: s.ResourceWorkspaces}
		if size := proto.Size(answer); size <= 4<<20 {
			t.Fatalf("answer is %d bytes, want over 4 MiB", size)
		}
	})
	workspaceID, resourceID := uuid.NewString(), uuid.NewString()
	cp.Place(workspaceID, placed, time.Time{}, resourceID)

	gate := cp.gate()
	gate.http.Timeout = 0
	admission, err := gate.Admit(t.Context(), cp.bearer())
	if err != nil {
		t.Fatal(err)
	}
	if got, err := admission.check(t.Context(), workspaceID, resourceID, time.Now()); err != nil || got != accepted {
		t.Fatalf("check = %q, %v, want accepted", got, err)
	}
}

func TestTenancyFilterDropsRecordsOutsideThePlacementWindows(t *testing.T) {
	now := time.Now()
	cp := tenancyControlPlane(t, now)
	captured := &capturingConsumers{}
	service, reader := newMeteredService(captured.consumers(t), cp)
	admission, err := service.gate.Admit(t.Context(), cp.bearer())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	logsResponse, err := exportRequest(
		ctx,
		service,
		service.logsSignal(),
		admission,
		plogotlp.NewExportRequestFromLogs(tenancyLogs(now)),
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := logsResponse.PartialSuccess().RejectedLogRecords(); got != wantRejected {
		t.Fatalf("rejected log records = %d, want %d", got, wantRejected)
	}
	requireRejectionMessage(t, logsResponse.PartialSuccess().ErrorMessage())
	if len(captured.logs) != 1 || captured.logs[0].LogRecordCount() != wantAccepted {
		t.Fatalf("stored %v, want %d log records", captured.logs, wantAccepted)
	}
	for i := range captured.logs[0].ResourceLogs().Len() {
		resourceLogs := captured.logs[0].ResourceLogs().At(i)
		record := resourceLogs.ScopeLogs().At(0).LogRecords().At(0)
		if record.Body().Str() != strconv.FormatBool(true) {
			t.Fatalf("stored a record that should be rejected: %v", record.Body().Str())
		}
		requireWorkspaceClusterRemoved(t, resourceLogs.Resource())
	}

	tracesRequest := ptraceotlp.NewExportRequestFromTraces(tenancyTraces(now))
	tracesResponse, err := exportRequest(ctx, service, service.tracesSignal(), admission, tracesRequest)
	if err != nil {
		t.Fatal(err)
	}
	if got := tracesResponse.PartialSuccess().RejectedSpans(); got != wantRejected {
		t.Fatalf("rejected spans = %d, want %d", got, wantRejected)
	}
	if len(captured.traces) != 1 || captured.traces[0].SpanCount() != wantAccepted {
		t.Fatalf("stored %d spans, want %d", captured.traces[0].SpanCount(), wantAccepted)
	}
	for i := range captured.traces[0].ResourceSpans().Len() {
		requireWorkspaceClusterRemoved(t, captured.traces[0].ResourceSpans().At(i).Resource())
	}

	metricsRequest := pmetricotlp.NewExportRequestFromMetrics(tenancyMetrics(now))
	metricsResponse, err := exportRequest(ctx, service, service.metricsSignal(), admission, metricsRequest)
	if err != nil {
		t.Fatal(err)
	}
	if got := metricsResponse.PartialSuccess().RejectedDataPoints(); got != 2*wantRejected {
		t.Fatalf("rejected data points = %d, want %d", got, 2*wantRejected)
	}
	if len(captured.metrics) != 1 || captured.metrics[0].DataPointCount() != 2*wantAccepted {
		t.Fatalf("stored %d data points, want %d", captured.metrics[0].DataPointCount(), 2*wantAccepted)
	}
	for i := range captured.metrics[0].ResourceMetrics().Len() {
		requireClusterStamp(t, captured.metrics[0].ResourceMetrics().At(i).Resource())
	}
	requireRejectionMetrics(t, reader, 1+1+2)
}

func TestFullyAcceptedRequestsReportNoPartialSuccess(t *testing.T) {
	service, recorder, cp := newTestService(t, nil)
	response := post(t, service, cp.bearer(), protobufContentType, "", protoBody(t))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d", response.Code)
	}
	decoded := plogotlp.NewExportResponse()
	if err := decoded.UnmarshalProto(response.Body.Bytes()); err != nil {
		t.Fatal(err)
	}
	if decoded.PartialSuccess().RejectedLogRecords() != 0 || decoded.PartialSuccess().ErrorMessage() != "" {
		t.Fatalf("partial success = %v", decoded.PartialSuccess())
	}
	if len(recorder.received) != 1 {
		t.Fatalf("consumer received %d requests", len(recorder.received))
	}
}

func TestHTTPRejectionsArriveAsPartialSuccess(t *testing.T) {
	now := time.Now()
	cp := tenancyControlPlane(t, now)
	captured := &capturingConsumers{}
	service := newGatedService(captured.consumers(t), cp)
	body, err := plogotlp.NewExportRequestFromLogs(tenancyLogs(now)).MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	response := post(t, service, cp.bearer(), protobufContentType, "", body)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 with partial success", response.Code)
	}
	decoded := plogotlp.NewExportResponse()
	if err := decoded.UnmarshalProto(response.Body.Bytes()); err != nil {
		t.Fatal(err)
	}
	if decoded.PartialSuccess().RejectedLogRecords() != wantRejected {
		t.Fatalf("partial success = %v", decoded.PartialSuccess())
	}
	requireRejectionMessage(t, decoded.PartialSuccess().ErrorMessage())
}

func logsFor(workspaceIDs ...string) plogotlp.ExportRequest {
	logs := plog.NewLogs()
	now := pcommon.NewTimestampFromTime(time.Now())
	for _, workspaceID := range workspaceIDs {
		resourceLogs := logs.ResourceLogs().AppendEmpty()
		tagWorkspace(resourceLogs.Resource(), workspaceID)
		resourceLogs.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().SetTimestamp(now)
	}
	return plogotlp.NewExportRequestFromLogs(logs)
}

func exportFor(t *testing.T, service *Service, cp *controlPlane, workspaceIDs ...string) plogotlp.ExportResponse {
	t.Helper()
	admission, err := service.gate.Admit(t.Context(), cp.bearer())
	if err != nil {
		t.Fatal(err)
	}
	response, err := exportRequest(t.Context(), service, service.logsSignal(), admission, logsFor(workspaceIDs...))
	if err != nil {
		t.Fatal(err)
	}
	return response
}

// resourceLogs holds one log record of the placed workspace for each resource ID, an empty one naming none.
func resourceLogs(resourceIDs ...string) plogotlp.ExportRequest {
	logs := plog.NewLogs()
	now := pcommon.NewTimestampFromTime(time.Now())
	for _, resourceID := range resourceIDs {
		resourceLogs := logs.ResourceLogs().AppendEmpty()
		tagWorkspace(resourceLogs.Resource(), testWorkspaceID)
		if resourceID != "" {
			resourceLogs.Resource().Attributes().PutStr(resourceAttribute, resourceID)
		}
		resourceLogs.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().SetTimestamp(now)
	}
	return plogotlp.NewExportRequestFromLogs(logs)
}

func TestTenancyFilterDropsRecordsOfResourcesOutsideTheirWorkspace(t *testing.T) {
	cp := newPlacedControlPlane(t)
	const otherResource = "other-workspace-resource"
	cp.Place(testOtherWorkspaceID, time.Now().Add(-testPlacedFor), time.Time{}, otherResource)
	captured := &capturingConsumers{}
	service, reader := newMeteredService(captured.consumers(t), cp)
	admission, err := service.gate.Admit(t.Context(), cp.bearer())
	if err != nil {
		t.Fatal(err)
	}
	request := resourceLogs(testResourceID, "deleted-resource", otherResource, "")
	response, err := exportRequest(t.Context(), service, service.logsSignal(), admission, request)
	if err != nil {
		t.Fatal(err)
	}
	if got := response.PartialSuccess().RejectedLogRecords(); got != 2 {
		t.Fatalf("rejected log records = %d, want the deleted and the other workspace's resources' records", got)
	}
	if message := response.PartialSuccess().ErrorMessage(); !strings.Contains(message, string(rejectNoResource)+"=2") {
		t.Fatalf("partial success message %q lacks %s=2", message, rejectNoResource)
	}
	if len(captured.logs) != 1 || captured.logs[0].LogRecordCount() != 2 {
		t.Fatalf("stored %v, want the live resource's and the workspace's records", captured.logs)
	}
	got := counterValue(t, reader, rejectedMetric, senderKey.String(testClusterID),
		attribute.String(reasonKey, string(rejectNoResource)))
	if got != 2 {
		t.Fatalf("%s{%s} = %d, want 2", rejectedMetric, rejectNoResource, got)
	}
}

func TestRecordsMeetTheResourcesOfASnapshotYoungerThanThePlacementTTL(t *testing.T) {
	cp := newPlacedControlPlane(t)
	captured := &capturingConsumers{}
	service := newGatedService(captured.consumers(t), cp)
	admission, err := service.gate.Admit(t.Context(), cp.bearer())
	if err != nil {
		t.Fatal(err)
	}
	cp.Update(func(s *ingesttest.State) { s.ResourceWorkspaces = map[string]string{} })
	service.gate.cfg.PlacementTTL = time.Nanosecond
	response, err := exportRequest(t.Context(), service, service.logsSignal(), admission, resourceLogs(testResourceID))
	if err != nil {
		t.Fatal(err)
	}
	if got := response.PartialSuccess().RejectedLogRecords(); got != 1 {
		t.Fatalf("rejected log records = %d, want the record of the resource deleted after admission", got)
	}
}

func TestPlacementMissesRefetchAtMostOncePerInterval(t *testing.T) {
	cp := newPlacedControlPlane(t)
	captured := &capturingConsumers{}
	service := newGatedService(captured.consumers(t), cp)

	exportFor(t, service, cp, testWorkspaceID)
	exportFor(t, service, cp, testWorkspaceID)
	if list, _ := cp.Calls(); list != 1 {
		t.Fatalf("placements fetched %d times for cached hits, want 1", list)
	}

	cp.Place(testOtherWorkspaceID, time.Now().Add(-time.Minute), time.Time{})
	response := exportFor(t, service, cp, testOtherWorkspaceID)
	if response.PartialSuccess().RejectedLogRecords() != 0 {
		t.Fatalf("newly placed workspace rejected: %v", response.PartialSuccess())
	}
	if list, _ := cp.Calls(); list != 2 {
		t.Fatalf("placements fetched %d times, want a refetch on the miss", list)
	}

	response = exportFor(t, service, cp, testNeverPlacedID, testNeverPlacedID, testNeverPlacedID)
	if response.PartialSuccess().RejectedLogRecords() != 3 {
		t.Fatalf("never placed workspace: %v", response.PartialSuccess())
	}
	if list, _ := cp.Calls(); list != 3 {
		t.Fatalf("placements fetched %d times, want one refetch per request", list)
	}

	const interval = 200 * time.Millisecond
	service.gate.cfg.RefetchInterval = interval
	started := time.Now()
	exportFor(t, service, cp, testNeverPlacedID)
	exportFor(t, service, cp, testNeverPlacedID)
	if list, _ := cp.Calls(); list != 5 {
		t.Fatalf("placements fetched %d times, want one refetch per request", list)
	}
	if elapsed := time.Since(started); elapsed < interval {
		t.Fatalf("two refetches took %s, want them spaced by the refetch interval %s", elapsed, interval)
	}
}

func TestAMissAfterAnotherRequestRefetchedUsesThatSnapshotWithoutWaiting(t *testing.T) {
	cp := newPlacedControlPlane(t)
	captured := &capturingConsumers{}
	service := newGatedService(captured.consumers(t), cp)
	const interval = 50 * time.Millisecond
	service.gate.cfg.RefetchInterval = interval
	exportFor(t, service, cp, testWorkspaceID)
	time.Sleep(interval)
	waiting, err := service.gate.Admit(t.Context(), cp.bearer())
	if err != nil {
		t.Fatal(err)
	}
	exportFor(t, service, cp, testNeverPlacedID)
	if list, _ := cp.Calls(); list != 2 {
		t.Fatalf("placements fetched %d times, want the first fetch and the other request's refetch", list)
	}

	service.gate.cfg.RefetchInterval = time.Hour
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result, err := waiting.check(ctx, testNeverPlacedID, "", time.Now())
	if err != nil {
		t.Fatalf("check waited for another refetch: %v", err)
	}
	if result != rejectNotPlaced {
		t.Fatalf("verdict = %q, want %q", result, rejectNotPlaced)
	}
	if list, _ := cp.Calls(); list != 2 {
		t.Fatalf("placements fetched %d times, want the other request's refetch reused", list)
	}
}

func TestAMissOlderThanTheSnapshotIsRejectedWithoutARefetch(t *testing.T) {
	cp := newPlacedControlPlane(t)
	captured := &capturingConsumers{}
	service := newGatedService(captured.consumers(t), cp)
	service.gate.cfg.RefetchInterval = time.Hour
	exportFor(t, service, cp, testWorkspaceID)

	logs := plog.NewLogs()
	resourceLogs := logs.ResourceLogs().AppendEmpty()
	tagWorkspace(resourceLogs.Resource(), testNeverPlacedID)
	old := pcommon.NewTimestampFromTime(time.Now().Add(-2 * testClockSkew))
	resourceLogs.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().SetTimestamp(old)
	admission, err := service.gate.Admit(t.Context(), cp.bearer())
	if err != nil {
		t.Fatal(err)
	}
	request := plogotlp.NewExportRequestFromLogs(logs)
	response, err := exportRequest(t.Context(), service, service.logsSignal(), admission, request)
	if err != nil {
		t.Fatal(err)
	}
	if got := response.PartialSuccess().RejectedLogRecords(); got != 1 {
		t.Fatalf("rejected log records = %d, want the old record of the unknown workspace", got)
	}
	if list, _ := cp.Calls(); list != 1 {
		t.Fatalf("placements fetched %d times, want no refetch for a record older than the snapshot", list)
	}
}

// TestHTTPRecordsOfAPlacementOpenedAfterTheLastFetchAreAdmitted sends a new workspace's first
// records right after cluster logs fetched the snapshot, within the refetch interval.
func TestHTTPRecordsOfAPlacementOpenedAfterTheLastFetchAreAdmitted(t *testing.T) {
	service, recorder, cp := newTestService(t, nil)
	const interval = 200 * time.Millisecond
	service.gate.cfg.RefetchInterval = interval
	priming := testLogsRequest()
	priming.Logs().ResourceLogs().At(0).Resource().Attributes().Remove(workspaceAttribute)
	body, err := priming.MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	if response := post(t, service, cp.bearer(), protobufContentType, "", body); response.Code != http.StatusOK {
		t.Fatalf("prime cluster placement snapshot: HTTP %d", response.Code)
	}

	cp.Place(testOtherWorkspaceID, time.Now().Add(-time.Minute), time.Time{})
	workload := testLogsRequest()
	workload.Logs().ResourceLogs().At(0).Resource().Attributes().PutStr(workspaceAttribute, testOtherWorkspaceID)
	const marker = "new-placement-marker"
	workload.Logs().ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body().SetStr(marker)
	body, err = workload.MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	response := post(t, service, cp.bearer(), protobufContentType, "", body)
	if response.Code != http.StatusOK {
		t.Fatalf("placed workload: HTTP %d", response.Code)
	}
	decoded := plogotlp.NewExportResponse()
	if err := decoded.UnmarshalProto(response.Body.Bytes()); err != nil {
		t.Fatal(err)
	}
	if rejected := decoded.PartialSuccess().RejectedLogRecords(); rejected != 0 {
		t.Fatalf("rejected %d records of the new placement, want 0", rejected)
	}
	if list, _ := cp.Calls(); list != 2 {
		t.Fatalf("placements fetched %d times, want the priming fetch and one refetch", list)
	}
	if len(recorder.received) != 2 {
		t.Fatalf("storage holds %d batches, want the priming and the workload batch", len(recorder.received))
	}
	got := recorder.received[1].ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0).Body().Str()
	if got != marker {
		t.Fatalf("stored log body = %q, want %q", got, marker)
	}
}

func TestRevocationSeenOnRefetchFailsTheRequest(t *testing.T) {
	service, recorder, cp := newTestService(t, nil)
	if response := post(
		t,
		service,
		cp.bearer(),
		protobufContentType,
		"",
		protoBody(t),
	); response.Code != http.StatusOK {
		t.Fatalf("status = %d", response.Code)
	}
	cp.Update(func(s *ingesttest.State) { s.Revoked = true })
	body, err := logsFor(testOtherWorkspaceID).MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	response := post(t, service, cp.bearer(), protobufContentType, "", body)
	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 once the refetch sees the revocation", response.Code)
	}
	if len(recorder.received) != 1 {
		t.Fatalf("consumer received %d requests, want 1", len(recorder.received))
	}
}

// age makes everything the gate holds for the test cluster look fetched that long ago.
func age(gate *Gate, by time.Duration) {
	cluster := gate.cluster(testClusterID)
	state := *cluster.state.Load()
	state.fetchedAt = state.fetchedAt.Add(-by)
	cluster.state.Store(&state)
	for id, entry := range gate.retention.entries {
		entry.fetchedAt = entry.fetchedAt.Add(-by)
		gate.retention.entries[id] = entry
	}
}

// ageKeys makes the gate's key set look fetched that long ago.
func ageKeys(gate *Gate, by time.Duration) {
	state := *gate.keys.Load()
	state.fetchedAt, state.askedAt = state.fetchedAt.Add(-by), state.askedAt.Add(-by)
	gate.keys.Store(&state)
}

func TestTokensAreCheckedAgainstKeysNoOlderThanTheRefreshInterval(t *testing.T) {
	cp := newPlacedControlPlane(t)
	gate := cp.gate()
	gate.cfg.JWKSRefreshInterval = time.Minute
	previous, ingest := cp.SigningKey(), cp.bearer()
	purgeToken, _, err := ingesttoken.SignPurge(t.Context(), previous, time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	purge := bearer.Header(purgeToken)
	if _, err := gate.Admit(t.Context(), ingest); err != nil {
		t.Fatal(err)
	}
	if err := gate.AuthorizePurge(t.Context(), purge); err != nil {
		t.Fatal(err)
	}

	cp.Update(func(s *ingesttest.State) { s.Keys = []ingesttest.Signer{newSigningKey(t, testRotatedKeyID)} })
	ageKeys(gate, time.Minute)
	if _, err := gate.Admit(t.Context(), ingest); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("ingest token of an unpublished key = %v, want %v", err, ErrUnauthenticated)
	}
	ageKeys(gate, time.Minute)
	if err := gate.AuthorizePurge(t.Context(), purge); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("purge token of an unpublished key = %v, want %v", err, ErrUnauthenticated)
	}
	if _, err := gate.Admit(t.Context(), cp.bearer()); err != nil {
		t.Fatalf("token of the published key: %v", err)
	}
}

func TestAFailedKeyFetchAnswersEveryRequestWithoutUsableKeys(t *testing.T) {
	for name, age := range map[string]time.Duration{"no keys": 0, "keys fetched an hour ago": time.Hour} {
		t.Run(name, func(t *testing.T) {
			cp := newPlacedControlPlane(t)
			gate := cp.gate()
			gate.cfg.RefetchInterval = time.Minute
			token := cp.bearer()
			if age > 0 {
				if _, err := gate.Admit(t.Context(), token); err != nil {
					t.Fatal(err)
				}
				ageKeys(gate, age)
			}
			cp.Update(func(s *ingesttest.State) { s.Outage = true })
			_, before := cp.Calls()
			results := make(chan error)
			for range 5 {
				go func() {
					_, err := gate.Admit(t.Context(), token)
					results <- err
				}()
			}
			for range 5 {
				if err := <-results; !errors.Is(err, ErrAuthUnavailable) {
					t.Errorf("request without usable keys = %v, want a retryable failure", err)
				}
			}
			if _, after := cp.Calls(); after-before != 1 {
				t.Fatalf("JWKS fetched %d times, want 1", after-before)
			}

			cp.Update(func(s *ingesttest.State) { s.Outage = false })
			ageKeys(gate, time.Minute)
			if _, err := gate.Admit(t.Context(), token); err != nil {
				t.Fatalf("request after the refetch interval: %v", err)
			}
		})
	}
}

func TestKeysAreRefreshedHourlyUnderALongerInterval(t *testing.T) {
	cp := newPlacedControlPlane(t)
	gate := cp.gate()
	gate.cfg.JWKSRefreshInterval = 2 * time.Hour
	for range 2 {
		if _, err := gate.Admit(t.Context(), cp.bearer()); err != nil {
			t.Fatal(err)
		}
		ageKeys(gate, time.Hour)
	}
	if _, jwks := cp.Calls(); jwks != 2 {
		t.Fatalf("JWKS fetched %d times, want 2", jwks)
	}
}

func TestOneRequestRefreshesTheKeysWhileOthersUseTheLastSet(t *testing.T) {
	cp := newPlacedControlPlane(t)
	gate := cp.gate()
	token := cp.bearer()
	if _, err := gate.Admit(t.Context(), token); err != nil {
		t.Fatal(err)
	}
	ageKeys(gate, testJWKSRefresh-time.Minute)
	gate.cfg.JWKSRefreshInterval = time.Minute
	gate.http.Timeout = 0
	calls := hang(gate)
	asking := make(chan error, 1)
	go func() {
		_, err := gate.Admit(t.Context(), token)
		asking <- err
	}()
	<-calls.entered
	for range 3 {
		if _, err := gate.Admit(t.Context(), token); err != nil {
			t.Fatalf("request during the hanging fetch: %v", err)
		}
	}
	close(calls.release)
	if err := <-asking; err != nil {
		t.Fatalf("asking request: %v", err)
	}
	if _, jwks := cp.Calls(); jwks != 2 {
		t.Fatalf("JWKS fetched %d times, want the first fetch and one refresh", jwks)
	}
}

func TestAnUnchangedListKeepsTheSnapshotCurrent(t *testing.T) {
	cp := newPlacedControlPlane(t)
	captured := &capturingConsumers{}
	service := newGatedService(captured.consumers(t), cp)
	exportFor(t, service, cp, testWorkspaceID)
	age(service.gate, 2*testPlacementTTL)

	response := exportFor(t, service, cp, testWorkspaceID)
	if got := response.PartialSuccess().RejectedLogRecords(); got != 0 {
		t.Fatalf("rejected %d records of a placed workspace, want none", got)
	}
	if list, _ := cp.Calls(); list != 2 || cp.UnchangedCalls() != 1 {
		t.Fatalf("list calls = %d, unchanged = %d, want the first answer and one unchanged", list, cp.UnchangedCalls())
	}

	admission, err := service.gate.Admit(t.Context(), cp.bearer())
	if err != nil {
		t.Fatal(err)
	}
	got, err := admission.check(t.Context(), testNeverPlacedID, "", time.Now().Add(-2*testClockSkew))
	if err != nil || got != rejectNotPlaced {
		t.Fatalf("check = %q, %v, want %q", got, err, rejectNotPlaced)
	}
	if list, _ := cp.Calls(); list != 2 {
		t.Fatalf("list calls = %d, want none for a record older than the confirmed snapshot", list)
	}

	cp.Place(testOtherWorkspaceID, time.Now().Add(-time.Minute), time.Time{})
	age(service.gate, 2*testPlacementTTL)
	response = exportFor(t, service, cp, testOtherWorkspaceID)
	if got := response.PartialSuccess().RejectedLogRecords(); got != 0 || cp.UnchangedCalls() != 1 {
		t.Fatalf("rejected %d records after the list changed, %d unchanged answers", got, cp.UnchangedCalls())
	}
}

func TestOutageUsesTheLastAnswersForAnHour(t *testing.T) {
	answersUnavailable := func(cp *controlPlane) { cp.Update(func(s *ingesttest.State) { s.Outage = true }) }
	refusesConnections := func(cp *controlPlane) { cp.Close() }
	for _, test := range []struct {
		name     string
		outage   func(*controlPlane)
		age      time.Duration
		wantHTTP int
	}{
		{"unavailable answers", answersUnavailable, 59 * time.Minute, http.StatusOK},
		{"no connection", refusesConnections, 59 * time.Minute, http.StatusOK},
		{"over an hour", answersUnavailable, time.Hour, http.StatusServiceUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, _, cp := newTestService(t, nil)
			service.gate.cfg.PlacementTTL = time.Minute
			if got := post(t, service, cp.bearer(), protobufContentType, "", protoBody(t)); got.Code != http.StatusOK {
				t.Fatalf("status before the outage = %d", got.Code)
			}
			test.outage(cp)
			age(service.gate, test.age)
			got := post(t, service, cp.bearer(), protobufContentType, "", protoBody(t))
			if got.Code != test.wantHTTP {
				t.Fatalf("status = %d, want %d", got.Code, test.wantHTTP)
			}
		})
	}
}

func TestATimedOutFetchUsesTheLastAnswers(t *testing.T) {
	cp := newPlacedControlPlane(t)
	gate := cp.gate()
	if _, err := gate.Admit(t.Context(), cp.bearer()); err != nil {
		t.Fatal(err)
	}
	age(gate, 59*time.Minute)
	gate.cfg.PlacementTTL = time.Minute
	gate.http.Timeout = time.Nanosecond
	if _, err := gate.Admit(t.Context(), cp.bearer()); err != nil {
		t.Fatalf("admit while the control plane times out: %v", err)
	}
}

func TestOutageAsksTheControlPlaneOncePerRefetchInterval(t *testing.T) {
	service, _, cp := newTestService(t, nil)
	if got := post(t, service, cp.bearer(), protobufContentType, "", protoBody(t)); got.Code != http.StatusOK {
		t.Fatalf("status before the outage = %d", got.Code)
	}
	cp.Update(func(s *ingesttest.State) { s.Outage = true })
	service.gate.cfg.PlacementTTL = time.Minute
	service.gate.cfg.RefetchInterval = time.Hour
	service.gate.retention.retryInterval = time.Hour
	age(service.gate, 2*time.Minute)

	for range 3 {
		if got := post(t, service, cp.bearer(), protobufContentType, "", protoBody(t)); got.Code != http.StatusOK {
			t.Fatalf("status during the outage = %d", got.Code)
		}
	}
	if list, _ := cp.Calls(); list != 2 || len(cp.RetentionCalls()) != 2 {
		t.Fatalf(
			"list calls = %d, retention calls = %d, want one of each during the outage",
			list,
			len(cp.RetentionCalls()),
		)
	}
}

// hangingTransport holds each call until release is closed or the call's context ends, and then sends it.
type hangingTransport struct {
	entered chan struct{}
	release chan struct{}
}

// hang makes the gate's calls to the control plane hang.
func hang(gate *Gate) *hangingTransport {
	transport := &hangingTransport{entered: make(chan struct{}, 10), release: make(chan struct{})}
	gate.http.Transport = transport
	return transport
}

func (h *hangingTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	h.entered <- struct{}{}
	select {
	case <-h.release:
		return http.DefaultTransport.RoundTrip(request)
	case <-request.Context().Done():
		return nil, request.Context().Err()
	}
}

func TestOnlyTheAskingRequestWaitsForAHangingControlPlaneInAnOutage(t *testing.T) {
	cp := newPlacedControlPlane(t)
	gate := cp.gate()
	gate.cfg.PlacementTTL = time.Minute
	token := cp.bearer()
	if _, err := gate.Admit(t.Context(), token); err != nil {
		t.Fatal(err)
	}
	cp.Update(func(s *ingesttest.State) { s.Outage = true })
	age(gate, 2*time.Minute)
	if _, err := gate.Admit(t.Context(), token); err != nil {
		t.Fatal(err)
	}

	gate.http.Timeout = 0
	calls := hang(gate)
	asking := make(chan error, 1)
	go func() {
		_, err := gate.Admit(t.Context(), token)
		asking <- err
	}()
	<-calls.entered
	var others sync.WaitGroup
	for range 3 {
		others.Go(func() {
			if _, err := gate.Admit(t.Context(), token); err != nil {
				t.Errorf("request during the hanging call: %v", err)
			}
		})
	}
	others.Wait()
	select {
	case err := <-asking:
		t.Fatalf("the asking request ended before its call: %v", err)
	default:
	}
	close(calls.release)
	if err := <-asking; err != nil {
		t.Fatalf("asking request: %v", err)
	}
	if len(calls.entered) != 0 {
		t.Fatalf("%d more calls during the hanging one, want none", len(calls.entered))
	}
}

func TestRequestsWithoutASnapshotShareOneFailedCall(t *testing.T) {
	cp := newPlacedControlPlane(t)
	gate := cp.gate()
	gate.cfg.RefetchInterval = time.Hour
	if _, _, err := gate.keySet(t.Context()); err != nil {
		t.Fatal(err)
	}
	cp.Update(func(s *ingesttest.State) { s.Outage = true })
	calls := hang(gate)
	token := cp.bearer()
	var requests sync.WaitGroup
	for range 3 {
		requests.Go(func() {
			if _, err := gate.Admit(t.Context(), token); !errors.Is(err, ErrAuthUnavailable) {
				t.Errorf("admit without a snapshot = %v, want a retryable failure", err)
			}
		})
	}
	<-calls.entered
	close(calls.release)
	requests.Wait()
	if list, _ := cp.Calls(); list != 1 {
		t.Fatalf("list calls = %d, want one shared call", list)
	}
}

func TestACanceledRequestFinishesTheFetchOthersShare(t *testing.T) {
	cp := newPlacedControlPlane(t)
	gate := cp.gate()
	if _, _, err := gate.keySet(t.Context()); err != nil {
		t.Fatal(err)
	}
	calls := hang(gate)
	token := cp.bearer()
	ctx, cancel := context.WithCancel(t.Context())
	asking := make(chan error, 1)
	go func() {
		_, err := gate.Admit(ctx, token)
		asking <- err
	}()
	<-calls.entered
	cancel()
	close(calls.release)
	if err := <-asking; err != nil {
		t.Fatalf("fetch of a canceled request: %v", err)
	}
	if _, err := gate.Admit(t.Context(), token); err != nil {
		t.Fatal(err)
	}
	if list, _ := cp.Calls(); list != 1 {
		t.Fatalf("list calls = %d, want the canceled request's fetch reused", list)
	}
}

func TestOutageKeepsRecordsOfAnUnknownWorkspaceRetryable(t *testing.T) {
	service, recorder, cp := newTestService(t, nil)
	if got := post(t, service, cp.bearer(), protobufContentType, "", protoBody(t)); got.Code != http.StatusOK {
		t.Fatalf("status before the outage = %d", got.Code)
	}
	cp.Place(testOtherWorkspaceID, time.Now(), time.Time{})
	cp.Update(func(s *ingesttest.State) { s.Outage = true })
	body, err := logsFor(testOtherWorkspaceID).MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	response := post(t, service, cp.bearer(), protobufContentType, "", body)
	if response.Code != http.StatusServiceUnavailable || response.Header().Get(retryAfterHeader) == "" {
		t.Fatalf("status = %d, want a retryable 503", response.Code)
	}

	cp.Update(func(s *ingesttest.State) { s.Outage = false })
	if got := post(t, service, cp.bearer(), protobufContentType, "", body); got.Code != http.StatusOK {
		t.Fatalf("retry after the outage = %d", got.Code)
	}
	if len(recorder.received) != 2 {
		t.Fatalf("stored %d batches, want the first and the retried one", len(recorder.received))
	}
}

func TestOnlyAnUnreachableControlPlaneLeavesTheSnapshotInUse(t *testing.T) {
	for _, test := range []struct {
		name     string
		update   func(*ingesttest.State)
		wantHTTP int
	}{
		{"revoked", func(s *ingesttest.State) { s.Revoked = true }, http.StatusForbidden},
		{"key retired", func(s *ingesttest.State) { s.Keys = nil }, http.StatusUnauthorized},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, _, cp := newTestService(t, nil)
			service.gate.cfg.PlacementTTL = time.Minute
			token := cp.bearer()
			requireStatus := func(want int) {
				t.Helper()
				age(service.gate, 2*time.Minute)
				if got := post(t, service, token, protobufContentType, "", protoBody(t)); got.Code != want {
					t.Fatalf("status = %d, want %d", got.Code, want)
				}
			}
			requireStatus(http.StatusOK)
			cp.Update(func(s *ingesttest.State) { s.Outage = true })
			requireStatus(http.StatusOK)
			cp.Update(func(s *ingesttest.State) { s.Outage = false })
			cp.Update(test.update)
			requireStatus(test.wantHTTP)
		})
	}
}

func TestOutageKeepsTheKeySetForAnHour(t *testing.T) {
	cp := newPlacedControlPlane(t)
	gate := cp.gate()
	gate.cfg.JWKSRefreshInterval = time.Minute
	if _, err := gate.Admit(t.Context(), cp.bearer()); err != nil {
		t.Fatal(err)
	}
	cp.Update(func(s *ingesttest.State) { s.Outage = true })
	ageKeys(gate, 59*time.Minute)
	unknown := bearer.Header(signedWith(t, newSigningKey(t, testRotatedKeyID), ingesttoken.Audience, time.Now()))
	for range 2 {
		if _, err := gate.Admit(t.Context(), unknown); !errors.Is(err, ErrAuthUnavailable) {
			t.Fatalf("token signed by an unknown key = %v, want a retryable failure", err)
		}
		if _, err := gate.Admit(t.Context(), cp.bearer()); err != nil {
			t.Fatalf("token signed by a known key: %v", err)
		}
	}
	if _, jwks := cp.Calls(); jwks != 2 {
		t.Fatalf("JWKS fetched %d times, want the first fetch and one failed refresh", jwks)
	}

	ageKeys(gate, time.Minute)
	if _, err := gate.Admit(t.Context(), cp.bearer()); !errors.Is(err, ErrAuthUnavailable) {
		t.Fatalf("token checked against keys fetched an hour ago = %v, want a retryable failure", err)
	}
	cp.Update(func(s *ingesttest.State) { s.Outage = false })
	ageKeys(gate, time.Minute)
	if _, err := gate.Admit(t.Context(), cp.bearer()); err != nil {
		t.Fatalf("token after the outage: %v", err)
	}
}

func TestRecordsOlderThanTheMaxLatenessAreRejected(t *testing.T) {
	now := time.Now()
	cp := newControlPlane(t)
	cp.Place(testWorkspaceID, now.Add(-10*testMaxRecordLateness), time.Time{})
	captured := &capturingConsumers{}
	service := newGatedService(captured.consumers(t), cp)
	admission, err := service.gate.Admit(t.Context(), cp.bearer())
	if err != nil {
		t.Fatal(err)
	}
	logs := plog.NewLogs()
	tooLate, inTime := now.Add(-testMaxRecordLateness-time.Minute), now.Add(-testMaxRecordLateness+time.Minute)
	for _, at := range []time.Time{tooLate, inTime} {
		resourceLogs := logs.ResourceLogs().AppendEmpty()
		tagWorkspace(resourceLogs.Resource(), testWorkspaceID)
		resourceLogs.ScopeLogs().AppendEmpty().LogRecords().AppendEmpty().SetTimestamp(pcommon.NewTimestampFromTime(at))
	}

	response, err := exportRequest(
		t.Context(),
		service,
		service.logsSignal(),
		admission,
		plogotlp.NewExportRequestFromLogs(logs),
	)
	if err != nil {
		t.Fatal(err)
	}
	if got := response.PartialSuccess().RejectedLogRecords(); got != 1 {
		t.Fatalf("rejected log records = %d, want 1", got)
	}
	if message := response.PartialSuccess().ErrorMessage(); !strings.Contains(message, string(rejectTooLate)+"=1") {
		t.Fatalf("partial success message %q lacks %s", message, rejectTooLate)
	}
	if len(captured.logs) != 1 || captured.logs[0].LogRecordCount() != 1 {
		t.Fatalf("stored %v, want the record within the lateness", captured.logs)
	}
}
