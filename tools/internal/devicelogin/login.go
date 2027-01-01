// Package devicelogin approves CLI device logins from a dashboard session.
package devicelogin

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"time"

	"connectrpc.com/connect/v2"

	authv1 "github.com/team-loco/loco/gen/go/loco/auth/v1"
	"github.com/team-loco/loco/internal/weblogin"
)

var (
	errLogin            = errors.New("locoadm failed")
	errLoginDrain       = errors.New("drain locoadm login output failed")
	errLoginOutputLimit = errors.New("locoadm login output exceeded scanner limit")
	errLoginStop        = errors.New("stop locoadm login failed")
	errDeviceApproval   = errors.New("approve the device code from the dashboard session failed")
)

// The code is in the link that approves the sign-in.
var deviceCodeLine = regexp.MustCompile(`^https?://\S+[?&]code=([^&\s]+)$`)

// Run starts cmd, a locoadm command that may sign in, approves the device code in the link it prints and
// waits for it to finish.
// transcript receives stdout for credential auditing; cmd.Stderr belongs to the caller.
func Run(ctx context.Context, cmd *exec.Cmd, transcript io.Writer, approve func(context.Context, string) error) error {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if checkErr := cmd.Start(); checkErr != nil {
		return fmt.Errorf("start locoadm login: %w", checkErr)
	}
	output := io.TeeReader(stdout, transcript)
	scanner := bufio.NewScanner(output)
	code := ""
	for code == "" && scanner.Scan() {
		if match := deviceCodeLine.FindStringSubmatch(scanner.Text()); match != nil {
			code = match[1]
		}
	}
	if scanner.Err() != nil {
		return errors.Join(errLoginOutputLimit, stopLogin(cmd, output))
	}
	if code == "" {
		return cmd.Wait()
	}
	if checkErr := approve(ctx, code); checkErr != nil {
		return errors.Join(checkErr, stopLogin(cmd, output))
	}
	_, copyErr := io.Copy(io.Discard, output)
	if waitErr := cmd.Wait(); copyErr != nil || waitErr != nil {
		return errLogin
	}
	return nil
}

func stopLogin(cmd *exec.Cmd, output io.Reader) error {
	if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return errLoginStop
	}
	// Capture queued stdout before Wait closes the pipe.
	_, drainErr := io.Copy(io.Discard, output)
	stopErr := cmd.Wait()
	var exit *exec.ExitError
	if errors.As(stopErr, &exit) && exit.ExitCode() == -1 {
		stopErr = nil
	}
	if drainErr != nil {
		return errors.Join(errLoginDrain, stopErr)
	}
	return stopErr
}

const (
	unavailableAttempts = 5
	unavailableRetry    = 2 * time.Second
)

// SignIn signs a development account in to the API at host as the dashboard does, retrying while the
// API reports itself unavailable.
func SignIn(ctx context.Context, host, email, password string) (*weblogin.Session, error) {
	var session *weblogin.Session
	err := whileUnavailable(ctx, func() error {
		var err error
		session, err = weblogin.SignIn(ctx, host, email, password)
		return err
	})
	if err != nil {
		return nil, err
	}
	return session, nil
}

// Approve approves the device code from a dashboard session, retrying while the API reports itself unavailable.
func Approve(ctx context.Context, session *weblogin.Session, code string) error {
	err := whileUnavailable(ctx, func() error {
		_, err := session.Clients.Auth.ApproveDeviceLogin(ctx, &authv1.ApproveDeviceLoginRequest{UserCode: code})
		return err
	})
	if err != nil {
		return fmt.Errorf("%w (RPC %s)", errDeviceApproval, connect.CodeOf(err))
	}
	return nil
}

func whileUnavailable(ctx context.Context, call func() error) error {
	for attempt := 1; ; attempt++ {
		err := call()
		if connect.CodeOf(err) != connect.CodeUnavailable || attempt == unavailableAttempts {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		case <-time.After(unavailableRetry):
		}
	}
}
