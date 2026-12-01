package main

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestReadinessAnswersOnceStarted(t *testing.T) {
	var ready atomic.Bool
	server := httptest.NewServer(probeHandler(&ready))
	t.Cleanup(server.Close)
	for _, c := range []struct {
		ready bool
		want  int
	}{
		{false, http.StatusServiceUnavailable},
		{true, http.StatusOK},
	} {
		ready.Store(c.ready)
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+readinessPath, nil)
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
		if response.StatusCode != c.want {
			t.Errorf("readiness with ready=%t = %d, want %d", c.ready, response.StatusCode, c.want)
		}
	}
}
