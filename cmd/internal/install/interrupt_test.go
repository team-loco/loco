package install

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	helmcommon "helm.sh/helm/v4/pkg/release/common"
	"k8s.io/client-go/rest"
)

// connectThrough returns the test cluster behind a proxy that passes each request to intercept first.
func connectThrough(t *testing.T, intercept func(*http.Request)) *Cluster {
	t.Helper()
	config := connect(t).config
	transport, err := rest.TransportFor(config)
	require.NoError(t, err)
	target, err := url.Parse(config.Host)
	require.NoError(t, err)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport, proxy.FlushInterval = transport, -1
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		intercept(request)
		proxy.ServeHTTP(w, request)
	}))
	t.Cleanup(func() {
		server.CloseClientConnections()
		server.Close()
	})
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	require.NoError(t, os.WriteFile(kubeconfig, fmt.Appendf(nil, `
apiVersion: v1
kind: Config
clusters: [{name: proxy, cluster: {server: %q}}]
contexts: [{name: %s, context: {cluster: proxy}}]
`, server.URL, testContext), 0600))
	t.Setenv("KUBECONFIG", kubeconfig)
	cluster, err := Connect(testContext)
	require.NoError(t, err)
	return cluster
}

// recordStatus returns the status a request writes to an existing revision of the control plane, if it writes one.
func recordStatus(request *http.Request) helmcommon.Status {
	if request.Method != http.MethodPut || !strings.Contains(request.URL.Path, "/sh.helm.release.v1."+ControlPlane) {
		return ""
	}
	body, err := io.ReadAll(request.Body)
	if err != nil {
		return ""
	}
	request.Body = io.NopCloser(bytes.NewReader(body))
	for _, status := range []helmcommon.Status{helmcommon.StatusPendingInstall, helmcommon.StatusFailed} {
		if bytes.Contains(body, []byte(status)) {
			return status
		}
	}
	return ""
}

func TestInterruptDuringAHookLeavesNoPendingRelease(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	failed := make(chan struct{})
	recorded := sync.OnceFunc(func() { close(failed) })
	cluster := connectThrough(t, func(request *http.Request) {
		switch recordStatus(request) {
		case helmcommon.StatusPendingInstall:
			// Helm records that the hook runs; the interrupt arrives while that write is on its way.
			cancel()
			select {
			case <-failed:
				time.Sleep(500 * time.Millisecond)
			case <-time.After(2 * time.Second):
			}
		case helmcommon.StatusFailed:
			recorded()
		default:
		}
	})
	release := publish(t, firstVersion, map[string]string{"hook.yaml": `
apiVersion: batch/v1
kind: Job
metadata: {name: hook, annotations: {helm.sh/hook: pre-install}}
spec:
  template:
    spec:
      restartPolicy: Never
      containers: [{name: hook, image: hook}]
`})

	err := cluster.Apply(ctx, controlPlaneStep(t), nil, release, func() {})

	require.ErrorIs(t, err, context.Canceled)
	require.ErrorContains(t, err, ControlPlane+" was interrupted")
	// A write Helm still has on its way lands within this time.
	time.Sleep(time.Second)
	require.Equal(t, helmcommon.StatusFailed, revision(t, cluster).Info.Status)
}
