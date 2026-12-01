package telemetry

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"testing"
	"time"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"

	"github.com/team-loco/loco/internal/systemtenant"
	"github.com/team-loco/loco/tests/e2e/platform"
)

// alertTimeout covers two of the API's one-minute alert evaluations after the telemetry is stored.
const alertTimeout = 4 * time.Minute

// TestAFullCollectorQueueReachesTheInstallWebhook exports a collector queue at 95% of its capacity as system
// telemetry and waits for the install webhook to receive the alert.
func TestAFullCollectorQueueReachesTheInstallWebhook(t *testing.T) {
	t.Parallel()
	const pod = "e2e-alert-collector"
	metrics := pmetric.NewMetrics()
	resource := metrics.ResourceMetrics().AppendEmpty()
	resource.Resource().Attributes().PutStr("loco.telemetry.scope", "platform")
	resource.Resource().Attributes().PutStr("k8s.pod.name", pod)
	list := resource.ScopeMetrics().AppendEmpty().Metrics()
	for name, value := range map[string]float64{
		"otelcol_exporter_queue_size":     95,
		"otelcol_exporter_queue_capacity": 100,
	} {
		metric := list.AppendEmpty()
		metric.SetName(name)
		point := metric.SetEmptyGauge().DataPoints().AppendEmpty()
		point.SetTimestamp(pcommon.NewTimestampFromTime(time.Now()))
		point.SetDoubleValue(value)
	}
	payload, err := pmetricotlp.NewExportRequestFromMetrics(metrics).MarshalProto()
	if err != nil {
		t.Fatal(err)
	}
	response := do(t, t.Context(), http.MethodPost, p.OTLPURL+"/v1/metrics", map[string]string{
		contentType: protobufContentType, authorizationHeader: "Bearer " + platform.SystemIngestToken,
	}, payload)
	if response.status != http.StatusOK {
		t.Fatalf("metric ingestion status %d: %s", response.status, response.body)
	}

	want := map[string]string{
		"alertname": "CollectorQueueBackingUp",
		"severity":  "warning",
		"cluster":   systemtenant.ControlPlaneClusterID,
		"pod":       pod,
	}
	platform.Eventually(t, alertTimeout, "the install webhook to receive the collector queue alert",
		func(context.Context) error {
			for _, event := range p.Webhook.Events() {
				if event.Type == "alert.firing" && maps.Equal(event.Data.Labels, want) {
					return nil
				}
			}
			return fmt.Errorf("no alert.firing with labels %v among %d events", want, len(p.Webhook.Events()))
		})
}
