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
// ends, and returns the local port. The port belongs to the test process; each connection goes
// through a kubectl port-forward that is started again when it has exited, because kubectl ends the
// whole forward when one forwarded connection breaks.
func (c *Cluster) PortForward(tb testing.TB, namespace, target string, remotePort int) int {
	tb.Helper()
	listener, err := (&net.ListenConfig{}).Listen(tb.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatal(err)
	}
	f := &forward{
		ctx:  tb.Context(),
		args: c.forwardArgs(namespace, target, remotePort),
		env:  c.env,
	}
	tb.Cleanup(func() {
		if err := listener.Close(); err != nil {
			tb.Error(err)
		}
		f.wg.Wait()
		if restarts, output := f.report(); restarts > 0 {
			tb.Logf("port-forward to %s/%s restarted %d times; kubectl output:\n%s", namespace, target, restarts,
				output)
		}
	})
	if _, err := f.upstream(); err != nil {
		tb.Fatal(fmt.Errorf("port-forward to %s/%s: %w", namespace, target, err))
	}
	f.wg.Go(func() { f.serve(listener) })
	return listener.Addr().(*net.TCPAddr).Port //nolint:errcheck // a TCP listener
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

	outputMu sync.Mutex
	output   strings.Builder
}

func (f *forward) report() (restarts int, output string) {
	f.mu.Lock()
	restarts = max(f.starts-1, 0)
	f.mu.Unlock()
	f.outputMu.Lock()
	defer f.outputMu.Unlock()
	return restarts, f.output.String()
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
	port, err := f.upstream()
	if err != nil {
		f.log("start: " + err.Error())
		return
	}
	upstream, err := (&net.Dialer{}).DialContext(f.ctx, "tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		f.log("dial: " + err.Error())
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
	reader, writer := io.Pipe()
	cmd.Stdout = writer
	cmd.Stderr = writer
	if err := cmd.Start(); err != nil {
		stop()
		return 0, err
	}
	exited := make(chan struct{})
	f.wg.Go(func() {
		err := cmd.Wait()
		f.log(fmt.Sprintf("kubectl exited: %v", err))
		f.close(writer)
		stop()
		close(exited)
	})
	ports := make(chan int, 1)
	f.wg.Go(func() {
		scanner := bufio.NewScanner(reader)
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
	})
	timeout, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	select {
	case f.port = <-ports:
		f.exited = exited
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
