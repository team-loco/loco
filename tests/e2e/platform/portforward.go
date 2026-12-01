package platform

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
)

var forwarding = regexp.MustCompile(`Forwarding from 127\.0\.0\.1:([0-9]+)`)

// PortForward forwards a stable local port to remotePort of target in namespace until the test
// ends, and returns the local port. The port belongs to the test process; each connection is relayed
// to a kubectl port-forward, and a new one is started when none is running.
func (c *Cluster) PortForward(tb testing.TB, namespace, target string, remotePort int) int {
	tb.Helper()
	listener, err := (&net.ListenConfig{}).Listen(tb.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	f := c.newForward(tb.Context(), namespace, target, remotePort)
	tb.Cleanup(func() {
		if err := listener.Close(); err != nil {
			tb.Error(err)
		}
		f.wg.Wait()
		restarts, failures, output := f.report()
		troubled := restarts > 0 || failures > 0
		if troubled || tb.Failed() {
			tb.Logf("port-forward to %s/%s: %d restarts, %d failed connections; kubectl output:\n%s", namespace, target,
				restarts, failures, output)
		}
	})
	if err := f.start(listener); err != nil {
		tb.Fatal(fmt.Errorf("port-forward to %s/%s: %w", namespace, target, err))
	}
	return listener.Addr().(*net.TCPAddr).Port //nolint:errcheck // a TCP listener
}

// newForward is a forward to remotePort of target in namespace that runs until ctx ends.
func (c *Cluster) newForward(ctx context.Context, namespace, target string, remotePort int) *forward {
	return &forward{ctx: ctx, args: c.forwardArgs(namespace, target, remotePort), env: c.env}
}

// start starts the first kubectl port-forward, then relays each connection listener accepts.
func (f *forward) start(listener net.Listener) error {
	if _, err := f.upstream(); err != nil {
		return err
	}
	f.wg.Go(func() { f.serve(listener) })
	return nil
}

func (c *Cluster) forwardArgs(namespace, target string, remotePort int) []string {
	return []string{
		diagnosticContext, c.kubeContext,
		"-n", namespace,
		"port-forward",
		"--address", "127.0.0.1",
		target,
		":" + strconv.Itoa(remotePort),
	}
}

// forward is the kubectl port-forward behind a local listener.
type forward struct {
	ctx  context.Context
	args []string
	env  []string
	wg   sync.WaitGroup

	mu     sync.Mutex
	port   int
	exited chan struct{}
	starts int
	failed int
	stop   context.CancelFunc

	outputMu sync.Mutex
	output   strings.Builder
}

func (f *forward) report() (restarts, failures int, output string) {
	f.mu.Lock()
	restarts, failures = max(f.starts-1, 0), f.failed
	f.mu.Unlock()
	f.outputMu.Lock()
	defer f.outputMu.Unlock()
	return restarts, failures, f.output.String()
}

// serve relays each accepted connection to the running kubectl port-forward.
func (f *forward) serve(listener net.Listener) {
	for {
		client, err := listener.Accept()
		if err != nil {
			return
		}
		f.wg.Go(func() { f.relay(client) })
	}
}

func (f *forward) relay(client net.Conn) {
	defer f.close(client)
	upstream, err := f.dial()
	if err != nil {
		f.log("relay: " + err.Error())
		f.mu.Lock()
		f.failed++
		f.mu.Unlock()
		return
	}
	defer f.close(upstream)
	stop := context.AfterFunc(f.ctx, func() {
		f.close(client)
		f.close(upstream)
	})
	defer stop()
	done := make(chan struct{}, 2)
	for _, pair := range [][2]net.Conn{{upstream, client}, {client, upstream}} {
		go func() {
			if _, err := io.Copy(pair[0], pair[1]); err != nil && !errors.Is(err, net.ErrClosed) {
				f.log("copy: " + err.Error())
			}
			if half, ok := pair[0].(*net.TCPConn); ok {
				if err := half.CloseWrite(); err != nil && !errors.Is(err, net.ErrClosed) {
					f.log("close write: " + err.Error())
				}
			}
			done <- struct{}{}
		}()
	}
	<-done
	<-done
}

// dial connects to a running kubectl port-forward. A forward that refuses the connection is
// stopped and replaced once; nothing has been relayed at that point.
func (f *forward) dial() (net.Conn, error) {
	var err error
	for range 2 {
		var port int
		if port, err = f.upstream(); err != nil {
			return nil, err
		}
		var conn net.Conn
		if conn, err = (&net.Dialer{}).DialContext(f.ctx, "tcp", "127.0.0.1:"+strconv.Itoa(port)); err == nil {
			return conn, nil
		}
		f.discard(port)
	}
	return nil, err
}

// discard stops the forward on port so the next upstream call starts a new one.
func (f *forward) discard(port int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.exited != nil && f.port == port {
		f.stop()
		f.exited = nil
	}
}

// upstream returns the local port of a running kubectl port-forward, starting one when none runs.
func (f *forward) upstream() (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.exited != nil {
		select {
		case <-f.exited:
		default:
			return f.port, nil
		}
	}
	ctx, stop := context.WithCancel(f.ctx)
	cmd := exec.CommandContext(ctx, "kubectl", f.args...)
	cmd.Env = f.env
	output, err := cmd.StdoutPipe()
	if err != nil {
		stop()
		return 0, err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		stop()
		return 0, err
	}
	exited := make(chan struct{})
	ports := make(chan int, 1)
	f.wg.Go(func() {
		scanner := bufio.NewScanner(output)
		for scanner.Scan() {
			line := scanner.Text()
			if match := forwarding.FindStringSubmatch(line); match != nil {
				if port, err := strconv.Atoi(match[1]); err == nil {
					select {
					case ports <- port:
					default:
					}
				}
				continue
			}
			f.log(line)
		}
		if err := scanner.Err(); err != nil {
			f.log("kubectl output: " + err.Error())
			stop()
		}
		f.log(fmt.Sprintf("kubectl exited: %v", cmd.Wait()))
		stop()
		close(exited)
	})
	timeout, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	select {
	case f.port = <-ports:
		f.exited, f.stop = exited, stop
		f.starts++
		return f.port, nil
	case <-exited:
		return 0, errors.New("kubectl exited before forwarding")
	case <-timeout.Done():
		stop()
		return 0, fmt.Errorf("no forward within %s: %w", readyTimeout, timeout.Err())
	}
}

func (f *forward) log(line string) {
	f.outputMu.Lock()
	defer f.outputMu.Unlock()
	f.output.WriteString(line + "\n")
}

func (f *forward) close(closer io.Closer) {
	if err := closer.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		f.log("close: " + err.Error())
	}
}
