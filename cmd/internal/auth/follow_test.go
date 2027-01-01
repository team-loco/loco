package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	"github.com/team-loco/loco/cmd/internal/keychain"
	"github.com/team-loco/loco/cmd/internal/logstream"
	authv1 "github.com/team-loco/loco/gen/go/loco/auth/v1"
	"github.com/team-loco/loco/gen/go/loco/auth/v1/authv1connect"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/gen/go/loco/observability/v1/observabilityv1connect"
	"github.com/team-loco/loco/internal/bearer"
	"github.com/team-loco/loco/internal/rpc"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	startToken   = "old"
	renewedToken = "renewed"
)

// expiringAPI ends the tail of startToken after one line, and sends one line to renewedToken, whose tail it
// ends too with refuseAll.
type expiringAPI struct {
	authv1connect.UnimplementedAuthServiceHandler
	observabilityv1connect.UnimplementedObservabilityServiceHandler

	store     *memoryStore
	expiresAt time.Time
	revoked   bool
	refuseAll bool
	cursors   []string
}

func (a *expiringAPI) RefreshCLIToken(
	context.Context, *authv1.RefreshCLITokenRequest,
) (*authv1.RefreshCLITokenResponse, error) {
	if a.revoked {
		return nil, connect.NewError(connect.CodeUnauthenticated, "revoked")
	}
	return &authv1.RefreshCLITokenResponse{Tokens: &authv1.CLITokens{
		AccessToken: renewedToken, RefreshToken: "renewed-refresh", ExpiresIn: 3600,
	}}, nil
}

func (a *expiringAPI) TailLogs(
	ctx context.Context,
	req *observabilityv1.TailLogsRequest,
	stream observabilityv1connect.ObservabilityServiceTailLogsServerStream,
) error {
	info, _ := connect.CallInfoForServerContext(ctx)
	token, _ := bearer.FromHeader(info.RequestHeader())
	a.cursors = append(a.cursors, req.GetParams().GetCursor())
	err := stream.Send(&observabilityv1.TailLogsResponse{
		Entries: []*observabilityv1.LogEntry{{Body: token, Timestamp: timestamppb.Now()}},
		Cursor:  "after-" + token,
	})
	if err != nil {
		return err
	}
	if token == startToken {
		stored := *a.store.token
		stored.ExpiresAt = a.expiresAt
		a.store.token = &stored
		return connect.NewError(connect.CodeUnauthenticated, "expired")
	}
	if a.refuseAll {
		return connect.NewError(connect.CodeUnauthenticated, "refused")
	}
	<-ctx.Done()
	return nil
}

func TestFollowingLogsOutlivesTheAccessToken(t *testing.T) {
	past := time.Now().Add(-time.Minute)
	for _, test := range []struct {
		name      string
		expiresAt time.Time
		revoked   bool
		refuseAll bool
		want      []string
		wantErr   bool
	}{
		{name: "expired", expiresAt: past, want: []string{startToken, renewedToken}},
		{name: "session revoked", expiresAt: past, revoked: true, want: []string{startToken}, wantErr: true},
		{
			name: "renewed token refused", expiresAt: past, refuseAll: true,
			want: []string{startToken, renewedToken}, wantErr: true,
		},
		{name: "refused before it expires", expiresAt: time.Now().Add(time.Hour), want: []string{startToken}, wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := &memoryStore{}
			handler := &expiringAPI{
				store:     store,
				expiresAt: test.expiresAt,
				revoked:   test.revoked,
				refuseAll: test.refuseAll,
			}
			server := connect.NewServer()
			authv1connect.RegisterAuthServiceHandler(server, handler)
			observabilityv1connect.RegisterObservabilityServiceHandler(server, handler)
			mux := http.NewServeMux()
			connecthttp.Mount(mux, server)
			api := httptest.NewServer(mux)
			t.Cleanup(api.Close)
			token := &keychain.UserToken{
				Host: api.URL, Token: startToken, RefreshToken: "old-refresh", ExpiresAt: time.Now().Add(time.Hour),
			}
			store.token = token

			ctx, stop := context.WithCancel(t.Context())
			t.Cleanup(stop)
			login := &storedLogin{host: api.URL, store: store, token: token}
			clients := rpc.ForLogin(api.URL, login.accessToken)
			logs := logstream.Client{Observability: clients.Observability}
			var got []string
			emit := func(entry *observabilityv1.LogEntry) error {
				got = append(got, entry.GetBody())
				if entry.GetBody() == renewedToken && !test.refuseAll {
					stop()
				}
				return nil
			}
			err := logs.Tail(ctx, logstream.Filter{}, past, emit)
			if (err != nil) != test.wantErr || !slices.Equal(got, test.want) {
				t.Fatalf("Tail printed %q and returned %v; want %q, error %v", got, err, test.want, test.wantErr)
			}
			if test.wantErr && !errors.Is(err, errSessionEnded) {
				t.Fatalf("Tail returned %v, want %v", err, errSessionEnded)
			}
			if !test.wantErr && handler.cursors[1] != "after-"+startToken {
				t.Fatalf("the second stream started at %q, want the first stream's cursor", handler.cursors[1])
			}
		})
	}
}
