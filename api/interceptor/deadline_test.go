package interceptor

import (
	"context"
	"errors"
	"testing"
	"time"

	"connectrpc.com/connect/v2"

	"github.com/team-loco/loco/api/audit"
	"github.com/team-loco/loco/gen/go/loco/audit/v1/auditv1connect"
)

func TestDeadlineInterceptorUnaryTimeout(t *testing.T) {
	t.Parallel()
	ic := NewDeadlineInterceptor(t.Context(), 10*time.Millisecond)
	next := func(ctx context.Context, _ connect.Spec, _ connect.ServerStream) error {
		<-ctx.Done()
		return ctx.Err()
	}
	wrapped := ic.Interceptor()(next)
	err := wrapped(t.Context(), connect.Spec{StreamType: connect.StreamTypeUnary}, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want DeadlineExceeded", err)
	}
}

func TestDeadlineInterceptorGivesListAuditTwoSearches(t *testing.T) {
	t.Parallel()
	configured := time.Hour
	ic := NewDeadlineInterceptor(t.Context(), configured)
	var deadline time.Time
	next := func(ctx context.Context, _ connect.Spec, _ connect.ServerStream) error {
		deadline, _ = ctx.Deadline()
		return nil
	}
	start := time.Now()
	spec := connect.Spec{StreamType: connect.StreamTypeUnary, Procedure: auditv1connect.AuditServiceListAuditProcedure}
	if err := ic.Interceptor()(next)(t.Context(), spec, nil); err != nil {
		t.Fatal(err)
	}
	if want := start.Add(configured + 2*audit.SearchStatementTimeout); deadline.Before(want) {
		t.Fatalf("ListAudit deadline = %s after start, want at least %s", deadline.Sub(start), want.Sub(start))
	}
}

func TestDeadlineInterceptorCancelsStreamsOnShutdown(t *testing.T) {
	t.Parallel()
	for _, streamType := range []connect.StreamType{
		connect.StreamTypeClient, connect.StreamTypeServer, connect.StreamTypeBidi,
	} {
		t.Run(streamType.String(), func(t *testing.T) {
			shutdownCtx, shutdown := context.WithCancel(t.Context())
			defer shutdown()
			ic := NewDeadlineInterceptor(shutdownCtx, time.Second)
			started := make(chan struct{})
			next := func(ctx context.Context, _ connect.Spec, _ connect.ServerStream) error {
				close(started)
				<-ctx.Done()
				return ctx.Err()
			}
			wrapped := ic.Interceptor()(next)
			errCh := make(chan error, 1)
			go func() { errCh <- wrapped(t.Context(), connect.Spec{StreamType: streamType}, nil) }()
			<-started
			shutdown()
			select {
			case err := <-errCh:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("err = %v, want Canceled", err)
				}
			case <-time.After(time.Second):
				t.Fatal("stream was not canceled on shutdown")
			}
		})
	}
}
