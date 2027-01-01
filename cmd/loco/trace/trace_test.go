package trace

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/stretchr/testify/require"
	"github.com/team-loco/loco/cmd/loco/cmdutil"
	observabilityv1 "github.com/team-loco/loco/gen/go/loco/observability/v1"
	"github.com/team-loco/loco/gen/go/loco/observability/v1/observabilityv1connect"
	"github.com/team-loco/loco/internal/rpc"
	"github.com/team-loco/loco/internal/rpc/rpctest"
)

// resettingServer resets its first tail before a trace and its second after one.
type resettingServer struct {
	observabilityv1connect.UnimplementedObservabilityServiceHandler

	cursors []string
	done    context.CancelFunc
}

func (s *resettingServer) TailTraces(
	_ context.Context,
	req *observabilityv1.TailTracesRequest,
	stream observabilityv1connect.ObservabilityServiceTailTracesServerStream,
) error {
	s.cursors = append(s.cursors, req.GetCursor())
	switch len(s.cursors) {
	case 1:
		panic(http.ErrAbortHandler)
	case 2:
		if err := stream.Send(&observabilityv1.TailTracesResponse{
			Summaries: []*observabilityv1.TraceSummary{{TraceId: "listed"}, {TraceId: "a"}}, Cursor: "after-a",
		}); err != nil {
			return err
		}
		panic(http.ErrAbortHandler)
	default:
		s.done()
		return nil
	}
}

func TestFollowResumesAfterStreamReset(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	service := &resettingServer{done: cancel}
	server := connect.NewServer()
	observabilityv1connect.RegisterObservabilityServiceHandler(server, service)
	var scope cmdutil.TelemetryScope
	scope.Clients = rpc.NewClients(rpctest.HTTP2Client(t, server))
	var out bytes.Buffer
	listed := []*observabilityv1.TraceSummary{{TraceId: "listed"}}

	err := follow(ctx, scope, "", time.Now(), &tracePrinter{out: &out, json: true}, listed)

	require.ErrorIs(t, ctx.Err(), context.Canceled, "follow ended before the third tail: %v", err)
	require.Equal(t, []string{"", "", "after-a"}, service.cursors)
	lines := strings.Fields(out.String())
	require.Len(t, lines, 2)
	require.JSONEq(t, `{"traceId":"listed"}`, lines[0])
	require.JSONEq(t, `{"traceId":"a"}`, lines[1])
}
