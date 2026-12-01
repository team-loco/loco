package main

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestProbesAnswerLivenessAtOnceAndReadinessOnceStarted(t *testing.T) {
	var ready atomic.Bool
	server := httptest.NewServer(probeHandler(&ready))
	t.Cleanup(server.Close)
	status := func(path string) int {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if err = response.Body.Close(); err != nil {
			t.Fatal(err)
		}
		return response.StatusCode
	}
	for _, c := range []struct {
		ready               bool
		liveness, readiness int
	}{
		{false, http.StatusOK, http.StatusServiceUnavailable},
		{true, http.StatusOK, http.StatusOK},
	} {
		ready.Store(c.ready)
		if got := status(livenessPath); got != c.liveness {
			t.Errorf("liveness with ready=%t = %d, want %d", c.ready, got, c.liveness)
		}
		if got := status(readinessPath); got != c.readiness {
			t.Errorf("readiness with ready=%t = %d, want %d", c.ready, got, c.readiness)
		}
	}
}
