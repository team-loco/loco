package rpc

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
)

// RequestIDHeader is on every answer of the services people call, and on none of a proxy's own.
const RequestIDHeader = "X-Loco-Request-Id"

// ErrUnreachable is in the chain of a CodeUnavailable error without an answer that has a request ID.
var ErrUnreachable = errors.New("the Loco API did not answer")

// ResolveRequestID keeps the caller's request ID so one ID follows a request across services.
func ResolveRequestID(existing string) string {
	if existing != "" {
		return existing
	}
	return uuid.Must(uuid.NewV7()).String()
}

type requestIDKey struct{}

// WithRequestID records the ID of the request ctx serves, which outgoing calls forward.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

func RequestIDFrom(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(requestIDKey{}).(string)
	return id, ok
}

// RequestIDInterceptor forwards the request ID of the request ctx serves, logs a failed call's ID at
// DEBUG and marks an unanswered call with ErrUnreachable.
func RequestIDInterceptor(next connect.ClientFunc) connect.ClientFunc {
	return func(ctx context.Context, spec connect.Spec) (connect.ClientStream, error) {
		if id, ok := RequestIDFrom(ctx); ok && id != "" {
			// Client calls always attach CallInfo before running interceptors.
			info, _ := connect.CallInfoForClientContext(ctx)
			info.RequestHeader().Set(RequestIDHeader, id)
		}
		stream, err := next(ctx, spec)
		if err != nil {
			return nil, markUnreachable(err, "")
		}
		return &requestIDStream{ClientStream: stream, ctx: ctx, procedure: spec.Procedure}, nil
	}
}

type requestIDStream struct {
	connect.ClientStream
	ctx       context.Context
	procedure string
	once      sync.Once
}

func (s *requestIDStream) Send(msg any) error {
	return s.failed(s.ClientStream.Send(msg))
}

func (s *requestIDStream) Receive(msg any) error {
	return s.failed(s.ClientStream.Receive(msg))
}

func (s *requestIDStream) failed(err error) error {
	if err == nil || errors.Is(err, io.EOF) {
		return err
	}
	var requestID string
	if info, ok := connect.CallInfoForClientContext(s.ctx); ok {
		requestID = info.ResponseHeader().Get(RequestIDHeader)
	}
	s.once.Do(func() {
		slog.DebugContext(s.ctx, "rpc failed", "procedure", s.procedure, "request_id", requestID, "error", err)
	})
	return markUnreachable(err, requestID)
}

// markUnreachable leaves an error the API sent, which has the answer's request ID and no local cause.
func markUnreachable(err error, requestID string) error {
	unavailable, ok := errors.AsType[*connect.Error](err)
	if !ok || unavailable.Code() != connect.CodeUnavailable {
		return err
	}
	if requestID != "" && unavailable.Unwrap() == nil {
		return err
	}
	return unavailable.WithCause(ErrUnreachable)
}
