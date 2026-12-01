package ingest

import (
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/team-loco/loco/internal/bearer"
	"github.com/team-loco/loco/internal/ingesttoken"
	"github.com/team-loco/loco/internal/ingesttoken/ingesttest"
)

const (
	testClusterID         = "0199e0a4-0000-7000-8000-0000000000c1"
	testOtherWorkspaceID  = "22222222-3333-4444-5555-666666666666"
	testTokenLifetime     = time.Hour
	testPlacedFor         = time.Hour
	testClockSkew         = time.Minute
	testMaxRecordLateness = 2 * time.Hour
	testAuthTimeout       = 5 * time.Second
	testJWKSRefresh       = time.Hour
	testPlacementTTL      = time.Hour
	testPlacementRefetch  = time.Nanosecond
	testRetryAfter        = 30 * time.Second
	testCurrentKeyID      = "current"
	testRotatedKeyID      = "rotated"
	testSystemToken       = "control-plane-token"
	testSystemDays        = 21
)

type controlPlane struct {
	*ingesttest.ControlPlane
	t *testing.T
}

func newSigningKey(t *testing.T, id string) ingesttest.Signer {
	t.Helper()
	signer, err := ingesttest.NewSigner(id)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func newControlPlane(t *testing.T) *controlPlane {
	t.Helper()
	fake := ingesttest.Start([]ingesttest.Signer{newSigningKey(t, testCurrentKeyID)})
	t.Cleanup(fake.Close)
	return &controlPlane{ControlPlane: fake, t: t}
}

func (c *controlPlane) token(issuedAt time.Time) string {
	c.t.Helper()
	token, _, err := ingesttoken.Sign(c.t.Context(), c.SigningKey(), testClusterID, issuedAt, testTokenLifetime)
	if err != nil {
		c.t.Fatal(err)
	}
	return token
}

func (c *controlPlane) bearer() string {
	c.t.Helper()
	return bearer.Header(c.token(time.Now()))
}

func (c *controlPlane) gate() *Gate {
	return NewGate(GateConfig{
		ControlPlaneURL:     c.URL(),
		RequestTimeout:      testAuthTimeout,
		JWKSRefreshInterval: testJWKSRefresh,
		PlacementTTL:        testPlacementTTL,
		RetentionTTL:        testRetentionTTL,
		RefetchInterval:     testPlacementRefetch,
		ClockSkew:           testClockSkew,
		MaxRecordLateness:   testMaxRecordLateness,
		SystemToken:         testSystemToken,
		SystemRetentionDays: testSystemDays,
	})
}

// serviceReaders holds the reader of each test service's meter provider.
var serviceReaders sync.Map

func newGatedService(consumers Consumers, cp *controlPlane) *Service {
	cfg := ServiceConfig{MaxRequestBytes: testMaxRequestBytes, RetryAfter: testRetryAfter}
	reader := sdkmetric.NewManualReader()
	telemetry, err := NewTelemetry(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter(MeterName))
	if err != nil {
		cp.t.Fatal(err)
	}
	service := NewService(consumers, cp.gate(), cfg, telemetry)
	serviceReaders.Store(service, reader)
	return service
}

// collect reads the metrics the service has recorded.
func collect(t *testing.T, service *Service) metricdata.ResourceMetrics {
	t.Helper()
	value, _ := serviceReaders.Load(service)
	reader, ok := value.(*sdkmetric.ManualReader)
	if !ok {
		t.Fatal("service was not made by newGatedService")
	}
	var collected metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &collected); err != nil {
		t.Fatal(err)
	}
	return collected
}

// metricPoints returns the data points of the service's metric name whose attributes include want.
func metricPoints(
	t *testing.T,
	service *Service,
	name string,
	want ...attribute.KeyValue,
) []metricdata.DataPoint[int64] {
	t.Helper()
	collected := collect(t, service)
	var points []metricdata.DataPoint[int64]
	for _, scope := range collected.ScopeMetrics {
		for _, m := range scope.Metrics {
			sum, ok := m.Data.(metricdata.Sum[int64])
			if m.Name != name || !ok {
				continue
			}
			for _, point := range sum.DataPoints {
				if hasAttributes(point.Attributes, want) {
					points = append(points, point)
				}
			}
		}
	}
	return points
}

// counterValue sums the service's counter name over the data points whose attributes include want.
func counterValue(t *testing.T, service *Service, name string, want ...attribute.KeyValue) int64 {
	t.Helper()
	var total int64
	for _, point := range metricPoints(t, service, name, want...) {
		total += point.Value
	}
	return total
}

func hasAttributes(set attribute.Set, want []attribute.KeyValue) bool {
	for _, kv := range want {
		if value, ok := set.Value(kv.Key); !ok || value != kv.Value {
			return false
		}
	}
	return true
}

func newPlacedControlPlane(t *testing.T) *controlPlane {
	t.Helper()
	cp := newControlPlane(t)
	cp.Place(testWorkspaceID, time.Now().Add(-testPlacedFor), time.Time{}, testResourceID)
	return cp
}
