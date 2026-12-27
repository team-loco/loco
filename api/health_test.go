package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/team-loco/loco/api/db/dbtest"
	"go.opentelemetry.io/otel"
)

func serveReady(t *testing.T, ping func(context.Context) error) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	readyHandler(ping)(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, readyPath, nil))
	return rec
}

func TestReadyHandlerHidesTheError(t *testing.T) {
	rec := serveReady(t, func(context.Context) error {
		return errors.New("dial tcp db.internal:5432: refused")
	})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if body := rec.Body.String(); !strings.Contains(body, "postgres") || strings.Contains(body, "db.internal") {
		t.Fatalf("body = %q, want it to name postgres and hide the error", body)
	}
}

func TestReadyHandlerBoundsSlowDatabase(t *testing.T) {
	start := time.Now()
	rec := serveReady(t, func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
	if elapsed := time.Since(start); elapsed > 2*readinessTimeout {
		t.Fatalf("took %s, want about %s", elapsed, readinessTimeout)
	}
}

func TestReadyHandlerFollowsTheDatabase(t *testing.T) {
	pool := dbtest.NewPool(t)
	if rec := serveReady(t, pool.Ping); rec.Code != http.StatusOK {
		t.Fatalf("healthy status = %d, want 200", rec.Code)
	}
	pool.Close()
	if rec := serveReady(t, pool.Ping); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("database down status = %d, want 503", rec.Code)
	}
	rec := httptest.NewRecorder()
	liveHandler(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, livePath, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("live status = %d, want 200", rec.Code)
	}
}

func TestReadyHandlerRecordsNoSpans(t *testing.T) {
	recorder := recordGlobalSpans(t)
	serveReady(t, func(ctx context.Context) error {
		_, span := otel.Tracer("test").Start(ctx, "ping")
		span.End()
		return nil
	})
	if spans := recorder.Ended(); len(spans) != 0 {
		t.Fatalf("spans = %v, want none", spanNames(spans))
	}
}
