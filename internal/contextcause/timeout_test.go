package contextcause

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestTimeoutCausePreservesHTTPTimeoutClassification(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(
		http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }),
	)
	defer server.Close()
	ctx, cancel := WithTimeout(t.Context(), 50*time.Millisecond, "test request")
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(req)
	if response != nil {
		if closeErr := response.Body.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}
	if !errors.Is(err, context.DeadlineExceeded) || !os.IsTimeout(err) {
		t.Fatalf("HTTP error = %v, want a deadline and timeout", err)
	}
	var timeout net.Error
	if !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("HTTP error = %v, want net.Error timeout semantics", err)
	}
	if cause := context.Cause(ctx); !strings.Contains(cause.Error(), "test request exceeded 50ms") {
		t.Fatalf("cause = %v, want operation and budget", cause)
	}
}
