package telemetry

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/tests/e2e/platform"

	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	workspacev1 "github.com/team-loco/loco/gen/go/loco/workspace/v1"
)

const (
	purgePath       = "/loco.telemetry.v1.TelemetryService/Purge"
	jsonContentType = "application/json"
	purgeTimeout    = 2 * time.Minute
)

// ingestToken waits for the agent to write the cluster's ingest token and returns it.
func ingestToken(t *testing.T) string {
	t.Helper()
	var token string
	platform.Eventually(t, ingestTokenTimeout, "the agent to write the ingest token", func(ctx context.Context) error {
		var err error
		if token, err = p.IngestToken(ctx, p.CollectorNamespace()); err == nil && token == "" {
			err = errors.New("empty ingest token")
		}
		return err
	})
	return token
}

// TestTelemetryPurgeRefusesEveryTokenButTheAPIs checks that the observability proxy's purge call
// answers 401 without a token, with the cluster's ingest token and with a user session.
func TestTelemetryPurgeRefusesEveryTokenButTheAPIs(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	token := ingestToken(t)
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

// TestIngestRefusesRecordsOfADeletedResource checks that the observability proxy rejects records
// naming a deleted resource while it stores those of a resource left in the same workspace.
func TestIngestRefusesRecordsOfADeletedResource(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	dir := t.TempDir()
	const kept, deleted = "e2e-kept", "e2e-deleted"
	platform.WriteLocoFile(t, dir, locofile.File{
		Partial: kept,
		Services: map[string]locofile.Service{
			kept:    platform.ImageService(p.PublicImage),
			deleted: platform.ImageService(p.PublicImage),
		},
	})
	w.MustLoco(t, dir, "deploy", "--yes")
	token := ingestToken(t)
	keptID, deletedID := w.ResourceID(t, kept), w.ResourceID(t, deleted)
	if _, err := p.User.Resource.DeleteResource(
		t.Context(),
		&resourcev1.DeleteResourceRequest{ResourceId: deletedID},
	); err != nil {
		t.Fatal(err)
	}
	platform.Eventually(
		t,
		ingestTokenTimeout,
		"ingest to reject the deleted resource's log and accept the kept one's",
		func(ctx context.Context) error {
			marker := "e2e-deleted-resource-" + rand.Text()[:8]
			status, rejected := postLogs(t, ctx, w.ID, deletedID, marker, "Bearer "+token)
			if status != http.StatusOK || rejected != 1 {
				return fmt.Errorf("deleted resource: HTTP %d with %d rejected, want 200 with one", status, rejected)
			}
			status, rejected = postLogs(t, ctx, w.ID, keptID, marker, "Bearer "+token)
			if status != http.StatusOK || rejected != 0 {
				return fmt.Errorf("kept resource: HTTP %d with %d rejected, want 200 with none", status, rejected)
			}
			return nil
		},
	)
}

// TestDeletingAWorkspacePurgesItsTelemetry checks that the API purges a deleted workspace's rows
// from ClickHouse through the observability proxy.
func TestDeletingAWorkspacePurgesItsTelemetry(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	dir := t.TempDir()
	const app = "e2e-purge"
	platform.WriteLocoFile(t, dir, locofile.File{
		Partial:  app,
		Services: map[string]locofile.Service{app: platform.ImageService(p.PublicImage)},
	})
	w.MustLoco(t, dir, "deploy", "--yes")
	token := ingestToken(t)
	marker := "e2e-purge-" + rand.Text()[:8]
	platform.Eventually(
		t,
		ingestTokenTimeout,
		"ingest to accept the placed workspace's log",
		func(ctx context.Context) error {
			status, rejected := postLogs(t, ctx, w.ID, "", marker, "Bearer "+token)
			if status != http.StatusOK || rejected != 0 {
				return fmt.Errorf("HTTP %d with %d rejected, want 200 with none", status, rejected)
			}
			return nil
		},
	)
	rows := "SELECT count() FROM otel_logs WHERE WorkspaceId = '" + w.ID + "'"
	platform.Eventually(t, ingestTokenTimeout, "the log to reach ClickHouse", func(ctx context.Context) error {
		count, err := p.ClickHouseCount(ctx, rows)
		if err == nil && count == 0 {
			err = errors.New("no rows yet")
		}
		return err
	})
	if _, err := p.User.Workspace.DeleteWorkspace(t.Context(), &workspacev1.DeleteWorkspaceRequest{
		WorkspaceId: w.ID, ConfirmDeleteApps: true,
	}); err != nil {
		t.Fatal(err)
	}
	platform.Eventually(t, purgeTimeout, "the purge to delete the workspace's rows", func(ctx context.Context) error {
		count, err := p.ClickHouseCount(ctx, rows)
		if err == nil && count != 0 {
			err = fmt.Errorf("%d rows left", count)
		}
		return err
	})
}
