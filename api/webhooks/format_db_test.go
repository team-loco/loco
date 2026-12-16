package webhooks_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	standardwebhooks "github.com/standard-webhooks/standard-webhooks/libraries/go"
	"github.com/team-loco/loco/api/events"
	"github.com/team-loco/loco/api/webhooks"
)

// chatReceiver answers like Slack or Discord at their real URLs: its client dials the test server for every host.
type chatReceiver struct {
	client *http.Client
	status int
	bodies chan []byte
}

func newChatReceiver(t *testing.T, secret string, status int) *chatReceiver {
	t.Helper()
	verifier, err := standardwebhooks.NewWebhook(secret)
	if err != nil {
		t.Fatal(err)
	}
	r := &chatReceiver{status: status, bodies: make(chan []byte, 1)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, readErr := io.ReadAll(req.Body)
		if readErr != nil {
			t.Errorf("read body: %v", readErr)
		}
		if verifyErr := verifier.Verify(body, req.Header); verifyErr != nil {
			t.Errorf("signature: %v", verifyErr)
		}
		if got := req.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q, want application/json", got)
		}
		r.bodies <- body
		w.WriteHeader(r.status)
	}))
	t.Cleanup(srv.Close)
	dial := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
	}
	r.client = &http.Client{Transport: &http.Transport{DialContext: dial}}
	return r
}

func TestChatWebhooksReceiveTheirFormat(t *testing.T) {
	tests := []struct {
		name, url string
		status    int
		want      string
	}{
		{
			name:   "slack",
			url:    "http://hooks.slack.com/services/T000/B000/XXXX",
			status: http.StatusOK,
			want:   `{"text":":red_circle: *Build failed: acme*\n<https://loco.example.com/org/%[1]s/wks/%[2]s|Open in Loco>"}`,
		},
		{
			name:   "discord",
			url:    "http://discord.com/api/webhooks/123/token",
			status: http.StatusNoContent,
			want: `{"embeds":[{"title":"Build failed: acme","url":"https://loco.example.com/org/%[1]s/wks/%[2]s",` +
				`"color":15026253,"timestamp":"%[3]s"}]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			hook, secret := f.webhook(t, f.workspaceID)
			f.setURL(t, hook.ID, tt.url)
			r := newChatReceiver(t, secret, tt.status)
			f.record(t, f.workspaceID, events.BuildFailed)
			config := testConfig
			config.WebURL = webURL
			f.deliverDue(t.Context(), t, webhooks.NewWorker(f.queries, f.provider, config, r.client, r.client))

			body := <-r.bodies
			var recorded string
			if err := f.pool.QueryRow(t.Context(), `SELECT to_char(recorded_at AT TIME ZONE 'UTC',
				'YYYY-MM-DD"T"HH24:MI:SS"Z"') FROM events`).Scan(&recorded); err != nil {
				t.Fatal(err)
			}
			want := fmt.Sprintf(tt.want, f.orgID, f.workspaceID, recorded)
			if string(body) != want {
				t.Fatalf("body =\n%s\nwant\n%s", body, want)
			}
			row := f.deliveries(t, hook.ID)[0]
			if row.Status != webhooks.StatusSucceeded || row.LastStatusCode != int32(tt.status) {
				t.Fatalf("delivery = %+v, want succeeded with %d", row, tt.status)
			}
		})
	}
}
