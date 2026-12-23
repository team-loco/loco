package rpc_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"

	"github.com/team-loco/loco/internal/rpc"
)

func TestHTTPClientUsesTheConfiguredProxy(t *testing.T) {
	const childEnv, target = "LOCO_TEST_PROXIED_CLIENT", "http://api.invalid"
	if os.Getenv(childEnv) != "" {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		response, err := rpc.NewHTTPClient().Do(request)
		if err == nil {
			err = response.Body.Close()
		}
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	hosts := make(chan string, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { hosts <- r.Host }))
	defer proxy.Close()
	// http.ProxyFromEnvironment reads the environment once per process.
	//nolint:gosec // the test binary runs itself
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$")
	child.Env = append(os.Environ(), childEnv+"=1", "HTTP_PROXY="+proxy.URL, "NO_PROXY=", "no_proxy=")
	if output, err := child.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
	if host := <-hosts; host != "api.invalid" {
		t.Fatalf("the proxy was asked for %q", host)
	}
}
