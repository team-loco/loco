package platform

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/team-loco/loco/internal/portforward"
)

const processStopTimeout = 15 * time.Second

// process is a host process of the run, logging to a file under the run's log directory.
type process struct {
	name string
	cmd  *exec.Cmd
	done chan struct{}
	// exit is how the process ended; its status stays in cmd.ProcessState.
	exit error
}

// processes are the host processes and port-forwards the run owns.
type processes struct {
	mu       sync.Mutex
	running  map[string]*process
	forwards []hostForward
}

// hostForward is a port-forward from a fixed host port for the rest of the run.
type hostForward struct {
	name    string
	forward *portforward.Forward
}

// forwardHost forwards host port local to remotePort of target in the loco namespace until the run ends.
func (p *Platform) forwardHost(ctx context.Context, name string, local int, target string, remotePort int) error {
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:"+strconv.Itoa(local))
	if err != nil {
		return err
	}
	f, err := p.startForward(p.runCtx, listener, locoNamespace, target, remotePort)
	if err != nil {
		return errors.Join(fmt.Errorf("forward %s: %w", name, err), listener.Close())
	}
	p.processes.mu.Lock()
	defer p.processes.mu.Unlock()
	p.processes.forwards = append(
		p.processes.forwards,
		hostForward{name: name, forward: f},
	)
	return nil
}

// hostForwards returns the run's host port-forwards.
func (p *Platform) hostForwards() []hostForward {
	p.processes.mu.Lock()
	defer p.processes.mu.Unlock()
	return slices.Clone(p.processes.forwards)
}

// startProcess starts binary with env added to the run's environment, appending its output to
// <log dir>/<name>.log.
func (p *Platform) startProcess(name string, env []string, binary string, args ...string) error {
	logFile, err := os.OpenFile(p.logPath(name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	// The process outlives the step that starts it, so only the run's end stops it.
	cmd := exec.CommandContext(p.runCtx, binary, args...)
	cmd.Env = append(append([]string{}, p.env...), env...)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	setCommandProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		return errors.Join(fmt.Errorf("start %s: %w", name, err), logFile.Close())
	}
	proc := &process{name: name, cmd: cmd, done: make(chan struct{})}
	go func() {
		proc.exit = cmd.Wait()
		if err := logFile.Close(); err != nil {
			logf("close the %s log: %v", name, err)
		}
		close(proc.done)
	}()
	p.processes.mu.Lock()
	defer p.processes.mu.Unlock()
	if p.processes.running == nil {
		p.processes.running = map[string]*process{}
	}
	p.processes.running[name] = proc
	return nil
}

// stopProcess stops the named process, with SIGKILL after processStopTimeout.
func (p *Platform) stopProcess(name string) {
	p.processes.mu.Lock()
	proc := p.processes.running[name]
	delete(p.processes.running, name)
	p.processes.mu.Unlock()
	if proc == nil {
		return
	}
	select {
	case <-proc.done:
		return
	default:
	}
	signalGroup(proc, syscall.SIGTERM)
	select {
	case <-proc.done:
	case <-time.After(processStopTimeout):
		signalGroup(proc, syscall.SIGKILL)
		<-proc.done
	}
}

// signalGroup signals the process group of proc, which exits on its own between the checks.
func signalGroup(proc *process, signal syscall.Signal) {
	if err := signalCommandGroup(proc.cmd, signal); err != nil && !errors.Is(err, os.ErrProcessDone) {
		logf("signal %s: %v", proc.name, err)
	}
}

func setCommandProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return signalCommandGroup(cmd, syscall.SIGKILL)
	}
}

func signalCommandGroup(cmd *exec.Cmd, signal syscall.Signal) error {
	err := syscall.Kill(-cmd.Process.Pid, signal)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

func (p *Platform) stopProcesses() {
	p.processes.mu.Lock()
	names := make([]string, 0, len(p.processes.running))
	for name := range p.processes.running {
		names = append(names, name)
	}
	p.processes.mu.Unlock()
	for _, name := range names {
		p.stopProcess(name)
	}
	for _, h := range p.hostForwards() {
		if err := h.forward.Close(); err != nil {
			logf("close the %s port-forward: %v", h.name, err)
		}
	}
}

func (p *Platform) logPath(name string) string {
	return filepath.Join(p.logDir, name+".log")
}
