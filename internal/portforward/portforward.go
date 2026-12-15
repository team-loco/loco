// Package portforward relays connections on a host listener to a kubectl port-forward and starts a new
// kubectl port-forward when the running one exits or refuses connections.
package portforward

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
	"time"
)

// startTimeout bounds how long one kubectl port-forward may take to report its local port.
const startTimeout = 2 * time.Minute

var forwarding = regexp.MustCompile(`Forwarding from 127\.0\.0\.1:([0-9]+)`)

// Forward is the kubectl port-forward behind a host listener.
type Forward struct {
	ctx      context.Context
	cancel   context.CancelFunc
	listener net.Listener
	args     []string
	env      []string
	wg       sync.WaitGroup

	// starting serializes kubectl starts; mu guards the fields below it, so Report and connections
	// to a running kubectl never wait for a start.
	starting sync.Mutex
	mu       sync.Mutex
	port     int
	exited   chan struct{}
	starts   int
	failed   int
	stop     context.CancelFunc

	outputMu sync.Mutex
	output   strings.Builder
}

// Start starts a kubectl port-forward with args and env, then relays each connection listener
// accepts to it until ctx ends or Close is called. args must forward from 127.0.0.1 to a port kubectl
// picks. The caller closes listener when Start fails; Close closes it otherwise.
func Start(ctx context.Context, listener net.Listener, env, args []string) (*Forward, error) {
	ctx, cancel := context.WithCancel(ctx)
	f := &Forward{ctx: ctx, cancel: cancel, listener: listener, args: args, env: env}
	if _, err := f.upstream(); err != nil {
		cancel()
		f.wg.Wait()
		return nil, err
	}
	f.wg.Go(f.serve)
	return f, nil
}

// Addr is the host address the forward listens on.
func (f *Forward) Addr() net.Addr {
	return f.listener.Addr()
}

// Close closes the listener, stops every relay and kubectl, and waits for them to end.
func (f *Forward) Close() error {
	f.cancel()
	err := f.listener.Close()
	f.wg.Wait()
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// Report returns how often kubectl was started again, how many connections found no forward, and
// kubectl's output with the relay's errors.
func (f *Forward) Report() (restarts, failures int, output string) {
	f.mu.Lock()
	restarts, failures = max(f.starts-1, 0), f.failed
	f.mu.Unlock()
	f.outputMu.Lock()
	defer f.outputMu.Unlock()
	return restarts, failures, f.output.String()
}

// serve relays each accepted connection to the running kubectl port-forward.
func (f *Forward) serve() {
	for {
		client, err := f.listener.Accept()
		if err != nil {
			return
		}
		f.wg.Go(func() { f.relay(client) })
	}
}

func (f *Forward) relay(client net.Conn) {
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
func (f *Forward) dial() (net.Conn, error) {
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
func (f *Forward) discard(port int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.exited != nil && f.port == port {
		f.stop()
		f.exited = nil
	}
}

// upstream returns the local port of a running kubectl port-forward, starting one when none runs.
func (f *Forward) upstream() (int, error) {
	if port, ok := f.running(); ok {
		return port, nil
	}
	f.starting.Lock()
	defer f.starting.Unlock()
	if port, ok := f.running(); ok {
		return port, nil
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
	timeout, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	select {
	case port := <-ports:
		f.mu.Lock()
		defer f.mu.Unlock()
		f.port, f.exited, f.stop = port, exited, stop
		f.starts++
		return port, nil
	case <-exited:
		return 0, errors.New("kubectl exited before forwarding")
	case <-timeout.Done():
		stop()
		return 0, fmt.Errorf("no forward within %s: %w", startTimeout, timeout.Err())
	}
}

// running returns the local port of the running kubectl port-forward, if one runs.
func (f *Forward) running() (int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.exited == nil {
		return 0, false
	}
	select {
	case <-f.exited:
		return 0, false
	default:
		return f.port, true
	}
}

func (f *Forward) log(line string) {
	f.outputMu.Lock()
	defer f.outputMu.Unlock()
	f.output.WriteString(line + "\n")
}

func (f *Forward) close(closer io.Closer) {
	if err := closer.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		f.log("close: " + err.Error())
	}
}
