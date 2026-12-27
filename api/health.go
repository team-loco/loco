package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"go.opentelemetry.io/otel/trace"
)

const (
	livePath  = "/livez"
	readyPath = "/readyz"
	// healthPath is the liveness path the chart of the latest release probes.
	healthPath = "/health"

	readinessTimeout = 2 * time.Second
)

// liveHandler answers 200 while the process serves HTTP and checks no dependency.
func liveHandler(w http.ResponseWriter, _ *http.Request) {
	fmt.Fprintln(w, "ok")
}

// unsampledProbe is a parent that makes every span of a probe's database calls non-recording.
var unsampledProbe = trace.NewSpanContext(trace.SpanContextConfig{
	TraceID: trace.TraceID{1},
	SpanID:  trace.SpanID{1},
	Remote:  true,
})

// readyHandler answers 200 when ping reaches PostgreSQL within readinessTimeout, and otherwise 503
// without the error's text. Only what every request needs belongs here: one failing dependency
// takes every replica out of service at once.
func readyHandler(ping func(context.Context) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(
			trace.ContextWithRemoteSpanContext(r.Context(), unsampledProbe), readinessTimeout,
		)
		defer cancel()
		if err := ping(ctx); err != nil {
			slog.WarnContext(ctx, "readiness check failed", "check", "postgres", "error", err)
			http.Error(w, "postgres unavailable", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	}
}
