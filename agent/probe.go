package main

import (
	"net/http"
	"sync/atomic"
)

// probeHandler answers the readiness probe once ready holds, without asking the API.
func probeHandler(ready *atomic.Bool) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}
}
