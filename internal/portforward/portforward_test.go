package portforward_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/team-loco/loco/internal/portforward"
)

// fakeKubectl makes the test binary act as a kubectl port-forward that serves one connection and
// exits, as kubectl does when it loses the pod.
const fakeKubectl = "PORTFORWARD_FAKE_KUBECTL"

func TestMain(m *testing.M) {
	if os.Getenv(fakeKubectl) != "" {
		os.Exit(serveOnce())
	}
	os.Exit(m.Run())
}

func serveOnce() int {
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return 1
	}
	fmt.Printf("Forwarding from %s -> 5000\n", listener.Addr())
	conn, err := listener.Accept()
	if err != nil {
		return 1
	}
	// The port closes before the reply ends, so a client that has read the reply finds it refusing.
	if listener.Close() != nil {
		return 1
	}
	if _, err = io.WriteString(conn, "pod\n"); err != nil {
		return 1
	}
	if conn.Close() != nil {
		return 1
	}
	return 0
}

func TestForwardStartsKubectlAgainAfterItExits(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err = os.Symlink(self, filepath.Join(bin, "kubectl")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f, err := portforward.Start(t.Context(), listener, append(os.Environ(), fakeKubectl+"=1"), nil)
	if err != nil {
		t.Fatal(errors.Join(err, listener.Close()))
	}
	for i := range 2 {
		conn, dialErr := (&net.Dialer{}).DialContext(t.Context(), "tcp", f.Addr().String())
		if dialErr != nil {
			t.Fatal(dialErr)
		}
		reply, readErr := io.ReadAll(conn)
		if readErr != nil || conn.Close() != nil {
			t.Fatalf("connection %d: %v", i, readErr)
		}
		if string(reply) != "pod\n" {
			t.Fatalf("connection %d got %q, want the pod's reply", i, reply)
		}
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	restarts, failures, output := f.Report()
	if restarts != 1 || failures != 0 {
		t.Fatalf("got %d restarts and %d failed connections, want 1 and 0; output:\n%s", restarts, failures, output)
	}
	if exits := strings.Count(output, "kubectl exited"); exits != 2 {
		t.Fatalf("%d kubectl processes were waited for, want 2; output:\n%s", exits, output)
	}
}
