package apps

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	standardwebhooks "github.com/standard-webhooks/standard-webhooks/libraries/go"
	webhookv1 "github.com/team-loco/loco/gen/go/loco/webhook/v1"
	"github.com/team-loco/loco/tests/e2e/platform"
)

func TestSystemWebhooksPersistAndSignDeliveries(t *testing.T) {
	// Restarting the shared API excludes parallel tests.
	type delivery struct {
		body    []byte
		headers http.Header
		path    string
	}
	received := make(chan delivery, 8)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		received <- delivery{body: body, headers: r.Header.Clone(), path: r.URL.Path}
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()
	ctx := t.Context()
	if _, err := p.User.Webhook.CreateWebhook(
		ctx,
		&webhookv1.CreateWebhookRequest{Installation: true, Url: receiver.URL},
	); connect.CodeOf(
		err,
	) != connect.CodePermissionDenied {
		t.Fatalf("non-admin creation = %v", err)
	}
	created, err := p.Admin.Webhook.CreateWebhook(
		ctx,
		&webhookv1.CreateWebhookRequest{
			Installation: true,
			Name:         "System alerts",
			Url:          receiver.URL,
			EventTypes:   []string{"cluster.recovered"},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	id := created.GetWebhook().GetId()
	t.Cleanup(func() {
		if _, deleteErr := p.Admin.Webhook.DeleteWebhook(
			context.WithoutCancel(ctx),
			&webhookv1.DeleteWebhookRequest{Installation: true, WebhookId: id},
		); deleteErr != nil {
			t.Error(deleteErr)
		}
	})
	rotated, err := p.Admin.Webhook.RotateWebhookSecret(
		ctx,
		&webhookv1.RotateWebhookSecretRequest{Installation: true, WebhookId: id, GracePeriodSeconds: 3600},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, updateErr := p.Admin.Webhook.UpdateWebhook(
		ctx,
		&webhookv1.UpdateWebhookRequest{
			Installation: true,
			WebhookId:    id,
			Name:         "Updated alerts",
			Url:          receiver.URL + "/updated",
			EventTypes:   []string{"alert.firing"},
		},
	); updateErr != nil {
		t.Fatal(updateErr)
	}
	p.StopAPI()
	if startErr := p.StartAPI(ctx); startErr != nil {
		t.Fatal(startErr)
	}
	listed, err := p.Admin.Webhook.ListWebhooks(ctx, &webhookv1.ListWebhooksRequest{Installation: true})
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, hook := range listed.GetWebhooks() {
		if hook.GetId() == id {
			found = hook.GetName() == "Updated alerts" && hook.GetPreviousSecretExpiresAt() != nil
		}
	}
	if !found {
		t.Fatal("API restart lost the saved installation webhook or rotation")
	}
	if _, err := p.Admin.Webhook.SendTestEvent(
		ctx,
		&webhookv1.SendTestEventRequest{Installation: true, WebhookId: id},
	); err != nil {
		t.Fatal(err)
	}
	verify := func() {
		t.Helper()
		select {
		case got := <-received:
			if got.path != "/updated" {
				t.Fatalf("delivery path = %s", got.path)
			}
			for _, secret := range []string{created.GetSecret(), rotated.GetSecret()} {
				verifier, err := standardwebhooks.NewWebhook(secret)
				if err != nil {
					t.Fatal(err)
				}
				if err := verifier.Verify(got.body, got.headers); err != nil {
					t.Fatalf("persisted signing secret failed verification: %v", err)
				}
			}
		case <-time.After(30 * time.Second):
			t.Fatal("installation test event did not arrive")
		}
	}
	verify()
	var delivered *webhookv1.WebhookDelivery
	platform.Eventually(t, 30*time.Second, "successful system webhook delivery", func(ctx context.Context) error {
		result, err := p.Admin.Webhook.ListWebhookDeliveries(
			ctx,
			&webhookv1.ListWebhookDeliveriesRequest{Installation: true, WebhookId: id},
		)
		if err != nil {
			return err
		}
		for _, d := range result.GetDeliveries() {
			if d.GetEventType() == "webhook.test" && d.GetStatus() == "succeeded" {
				delivered = d
				return nil
			}
		}
		return errors.New("no successful test delivery")
	})
	if delivered.GetLastStatusCode() != http.StatusOK {
		t.Fatalf("delivery's last status code = %d, want the receiver's 200", delivered.GetLastStatusCode())
	}
	if _, err := p.Admin.Webhook.RedeliverWebhookDelivery(
		ctx,
		&webhookv1.RedeliverWebhookDeliveryRequest{Installation: true, WebhookId: id, DeliveryId: delivered.GetId()},
	); err != nil {
		t.Fatal(err)
	}
	verify()
}
