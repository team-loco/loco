package platform

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"testing"

	"github.com/team-loco/loco/internal/portforward"
)

// PortForward forwards a stable local port to remotePort of target in namespace until the test
// ends, and returns the local port. The port belongs to the test process; each connection is relayed
// to a kubectl port-forward, and a new one is started when none is running.
func (c *Cluster) PortForward(tb testing.TB, namespace, target string, remotePort int) int {
	tb.Helper()
	listener, err := (&net.ListenConfig{}).Listen(tb.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	f, err := c.startForward(tb.Context(), listener, namespace, target, remotePort)
	if err != nil {
		tb.Fatal(errors.Join(fmt.Errorf("port-forward to %s/%s: %w", namespace, target, err), listener.Close()))
	}
	tb.Cleanup(func() {
		if err := f.Close(); err != nil {
			tb.Error(err)
		}
		restarts, failures, output := f.Report()
		if restarts > 0 || failures > 0 || tb.Failed() {
			tb.Logf("port-forward to %s/%s: %d restarts, %d failed connections; kubectl output:\n%s", namespace, target,
				restarts, failures, output)
		}
	})
	return listener.Addr().(*net.TCPAddr).Port //nolint:errcheck // a TCP listener
}

// startForward relays each connection listener accepts to remotePort of target in namespace until ctx ends.
func (c *Cluster) startForward(
	ctx context.Context, listener net.Listener, namespace, target string, remotePort int,
) (*portforward.Forward, error) {
	return portforward.Start(ctx, listener, c.env, []string{
		diagnosticContext, c.kubeContext,
		"-n", namespace,
		"port-forward",
		"--address", "127.0.0.1",
		target,
		":" + strconv.Itoa(remotePort),
	})
}
