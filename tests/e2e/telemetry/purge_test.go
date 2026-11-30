package telemetry

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/team-loco/loco/tests/e2e/platform"
)

const (
	purgePath       = "/loco.telemetry.v1.TelemetryService/Purge"
	jsonContentType = "application/json"
)

// TestTelemetryPurgeRefusesEveryTokenButTheAPIs checks that the observability proxy's purge call
// answers 401 without a token, with the cluster's ingest token and with a user session.
func TestTelemetryPurgeRefusesEveryTokenButTheAPIs(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	var token string
	platform.Eventually(t, ingestTokenTimeout, "the agent to write the ingest token", func(ctx context.Context) error {
		var err error
		if token, err = p.IngestToken(ctx, p.CollectorNamespace()); err == nil && token == "" {
			err = errors.New("empty ingest token")
		}
		return err
	})
	body := []byte(`{"workspaceId":"` + w.ID + `"}`)
	for name, header := range map[string]string{
		"no": "", "an ingest": "Bearer " + token, "a user session": "Bearer " + p.UserToken,
	} {
		headers := map[string]string{contentType: jsonContentType}
		if header != "" {
			headers[authorizationHeader] = header
		}
		if status := httpStatus(
			t,
			http.MethodPost,
			p.ObsProxyURL+purgePath,
			headers,
			body,
		); status != http.StatusUnauthorized {
			t.Errorf("purge with %s token: HTTP %d, want 401", name, status)
		}
	}
}
