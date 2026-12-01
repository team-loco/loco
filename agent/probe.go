package main

import (
	"net/http"
	"sync/atomic"
)

const (
	livenessPath  = "/livez"
	readinessPath = "/readyz"
)

// probeHandler answers liveness while the process serves and readiness once ready holds; neither asks the API.
func probeHandler(ready *atomic.Bool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(livenessPath, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc(readinessPath, func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return mux
}
