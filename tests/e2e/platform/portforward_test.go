package platform

import (
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	fakeKubectlEnv = "PLATFORM_FAKE_KUBECTL"
	fakePIDsEnv    = "PLATFORM_FAKE_KUBECTL_PIDS"
)

// TestFakeKubectl is the process the fake kubectl runs: it prints the line kubectl prints once it
// forwards, echoes what it receives, records its PID, and on SIGTERM stops listening but keeps
// running. It does nothing in an ordinary test run.
func TestFakeKubectl(t *testing.T) {
	if os.Getenv(fakeKubectlEnv) == "" {
		return
	}
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pids, err := os.OpenFile(os.Getenv(fakePIDsEnv), os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port //nolint:errcheck // a TCP listener
	if _, err := fmt.Fprintln(pids, os.Getpid(), port); err != nil {
		t.Fatal(err)
	}
	terminated := make(chan os.Signal, 1)
	signal.Notify(terminated, syscall.SIGTERM)
	go func() {
		<-terminated
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	}()
	fmt.Printf("Forwarding from 127.0.0.1:%d -> 80\n", port)
	for {
		conn, err := listener.Accept()
		if err != nil {
			select {}
		}
		go func() {
			if _, err := io.Copy(conn, conn); err != nil {
				t.Log(err)
			}
		}()
	}
}

func TestPortForwardReplacesAForwardThatIsGone(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	script := fmt.Sprintf("#!/bin/sh\nexec env %s=1 %q -test.run='^TestFakeKubectl$'\n", fakeKubectlEnv, executable)
	if err := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(dir, "pids")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(fakePIDsEnv, pidFile)
	c := &Cluster{kubeContext: "test", env: os.Environ()}
	port := c.PortForward(t, "ns", "pod/target", 80)

	echo(t, port)
	first := forwards(t, pidFile, 1)[0].pid

	// The forward has exited: the next connection starts a new one on the same local port.
	if err := syscall.Kill(first, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the first forward exiting", func() bool { return syscall.Kill(first, 0) != nil })
	echo(t, port)
	second := forwards(t, pidFile, 2)[1]

	// The forward still runs but refuses connections: the connection dials again on a new one.
	if err := syscall.Kill(second.pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the second forward refusing connections", func() bool {
		conn, err := dial(t, second.port)
		if err != nil {
			return true
		}
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
		return false
	})
	echo(t, port)
	forwards(t, pidFile, 3)
}

func dial(t *testing.T, port int) (net.Conn, error) {
	t.Helper()
	return (&net.Dialer{}).DialContext(t.Context(), "tcp", "127.0.0.1:"+strconv.Itoa(port))
}

func echo(t *testing.T, port int) {
	t.Helper()
	conn, err := dial(t, port)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	}()
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 4)
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != "ping" {
		t.Fatalf("echo through the forward: %q, %v", got, err)
	}
}

type fakeForward struct{ pid, port int }

// forwards reads the forwards the fake kubectl has started, which must number count.
func forwards(t *testing.T, file string, count int) []fakeForward {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != count {
		t.Fatalf("%d forwards started, want %d", len(lines), count)
	}
	started := make([]fakeForward, count)
	for i, line := range lines {
		if _, err := fmt.Sscan(line, &started[i].pid, &started[i].port); err != nil {
			t.Fatal(err)
		}
	}
	return started
}

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if done() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}
