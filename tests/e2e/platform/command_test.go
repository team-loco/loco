package platform

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestClusterCommandCancelsDescendantWriter(t *testing.T) {
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := listener.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "late-write")
	cluster := &Cluster{env: append(os.Environ(),
		"PLATFORM_COMMAND_WRITER=parent",
		"PLATFORM_COMMAND_ADDRESS="+listener.Addr().String(),
		"PLATFORM_COMMAND_MARKER="+marker,
	)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, commandErr := cluster.Command(ctx, executable, "-test.run=^TestCommandWriterProcess$")
		done <- commandErr
	}()
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	cancel()
	if err := <-done; err == nil {
		t.Fatal("canceled command succeeded")
	}
	// Release the descendant only after its command has returned.
	if _, err := conn.Write([]byte("write")); err != nil {
		t.Logf("descendant connection closed: %v", err)
	}
	if _, err := io.Copy(io.Discard, conn); err != nil {
		t.Logf("descendant connection closed: %v", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("descendant wrote after cancellation: stat error %v", err)
	}
}

func TestCommandWriterProcess(t *testing.T) {
	switch os.Getenv("PLATFORM_COMMAND_WRITER") {
	case "parent":
		executable, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestCommandWriterProcess$")
		cmd.Env = append(os.Environ(), "PLATFORM_COMMAND_WRITER=child")
		if err := cmd.Run(); err != nil {
			t.Fatal(err)
		}
	case "child":
		conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", os.Getenv("PLATFORM_COMMAND_ADDRESS"))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := io.ReadFull(conn, make([]byte, len("write"))); err != nil {
			return
		}
		if err := os.WriteFile(os.Getenv("PLATFORM_COMMAND_MARKER"), []byte("late"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestClusterCommandRunsAtRepositoryRoot(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cluster := &Cluster{root: root, env: os.Environ()}
	output, err := cluster.Command(t.Context(), "pwd")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(output); got != root {
		t.Fatalf("command directory = %s, want %s", got, root)
	}
}
