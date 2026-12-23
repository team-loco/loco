package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/team-loco/loco/tools/internal/devicelogin"
)

var (
	errInstallFinished    = errors.New("locoadm install finished before the interruption")
	errInstallInterrupted = errors.New("the interrupted locoadm install reported success")
	errInstallCrashed     = errors.New("locoadm install did not report the interruption")
	errReleaseNotPending  = errors.New("the control-plane chart never started installing")
	errVersions           = errors.New("the API and the worker's agent do not report the installed version")
)

const (
	// operatorFiles is where the operator pod holds the directory of locoadm init and the release files.
	operatorFiles   = "/operator"
	baselineRelease = operatorFiles + "/baseline.json"
	headRelease     = operatorFiles + "/head.json"

	installTimeout      = 20 * time.Minute
	pendingReleaseLabel = "owner=helm,name=" + controlPlaneRelease + ",status=pending-install"
)

func installationDirectory() string { return filepath.Join(operatorFiles, installationName) }

// platformCommand runs locoadm with an empty PATH.
func platformCommand(ctx context.Context, args ...string) (*exec.Cmd, *boundedOutput) {
	cmd := exec.CommandContext(ctx, locoadmExecutable, append(args, "--kube-context", "fixture")...)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "PATH=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	var stderr boundedOutput
	cmd.Stderr = &stderr
	if audit, ok := ctx.Value(auditKey{}).(*leakAudit); ok {
		cmd.Stderr = io.MultiWriter(&stderr, auditWriter{audit, cliStderr})
		cmd.Stdout = auditWriter{audit, cliStdout}
	}
	return cmd, &stderr
}

func installArguments() []string {
	return []string{"install", installationDirectory(), "--release", baselineRelease, "--device"}
}

// interruptInstall presses Ctrl-C while the control-plane chart is installing.
func interruptInstall(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, installTimeout)
	defer cancel()
	cmd, stderr := platformCommand(ctx, installArguments()...)
	if err := cmd.Start(); err != nil {
		return err
	}
	finished := make(chan error, 1)
	go func() { finished <- cmd.Wait() }()
	for {
		pending, err := kubectl(
			ctx,
			"-n",
			controlNamespace,
			kubectlGet,
			"secrets",
			"-l",
			pendingReleaseLabel,
			"-o",
			"name",
		)
		if err == nil && len(strings.TrimSpace(string(pending))) > 0 {
			break
		}
		select {
		case err = <-finished:
			return fmt.Errorf("%w: %w: %s", errInstallFinished, err, stderr.Bytes())
		case <-ctx.Done():
			return errors.Join(errReleaseNotPending, <-finished)
		case <-time.After(time.Second):
		}
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		return err
	}
	if err := <-finished; err == nil {
		return errInstallInterrupted
	}
	if !strings.Contains(string(stderr.Bytes()), controlPlaneRelease+" was interrupted") {
		return fmt.Errorf("%w: %s", errInstallCrashed, stderr.Bytes())
	}
	return nil
}

// installBaseline runs locoadm install to the end. Beside it, the fixture publishes the DNS records the command
// waits for and approves its sign-in.
func installBaseline(ctx context.Context, audit *leakAudit) error {
	ctx, cancel := context.WithTimeout(ctx, installTimeout)
	defer cancel()
	routed := make(chan error, 1)
	go func() {
		err := publishControlPlane(ctx)
		if err != nil {
			cancel()
		}
		routed <- err
	}()
	cmd, stderr := platformCommand(ctx, installArguments()...)
	cmd.Stdout = nil
	err := devicelogin.Run(ctx, cmd, auditWriter{audit, cliStdout}, func(ctx context.Context, code string) error {
		operatorPhase(phasePreLoginAudit)
		if err := audit.inspect(ctx, "before login"); err != nil {
			return err
		}
		operatorPhase(phaseLoginApprove)
		if err := approveDeviceCode(ctx, code); err != nil {
			return err
		}
		operatorPhase(phaseLoginApproved)
		return nil
	})
	if err != nil {
		cancel()
		return errors.Join(fmt.Errorf("locoadm install: %w: %s", err, stderr.Bytes()), <-routed)
	}
	return <-routed
}

func publishControlPlane(ctx context.Context) error {
	if err := waitObject(ctx, "cert-manager", "deployment/cert-manager-webhook"); err != nil {
		return err
	}
	if err := provisionIssuer(ctx); err != nil {
		return err
	}
	if err := waitObject(ctx, controlNamespace, "gateway/"+controlPlaneRelease); err != nil {
		return err
	}
	return configureGatewayDNS(ctx, false)
}

func waitObject(ctx context.Context, namespace, object string) error {
	for {
		if _, err := kubectl(ctx, "-n", namespace, kubectlGet, object); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for %s: %w", object, ctx.Err())
		case <-time.After(platformPoll):
		}
	}
}

// upgradePlatform runs locoadm upgrade to the checkout's release. Without a directory it keeps the installed values.
func upgradePlatform(ctx context.Context, directory ...string) error {
	ctx, cancel := context.WithTimeout(ctx, installTimeout)
	defer cancel()
	cmd, stderr := platformCommand(ctx, append(append([]string{"upgrade"}, directory...), "--release", headRelease)...)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("locoadm upgrade: %w: %s", err, stderr.Bytes())
	}
	return nil
}

// waitVersions waits until the API and the worker's agent both report version.
func waitVersions(ctx context.Context, version string) error {
	ctx, cancel := context.WithTimeout(ctx, platformReadyTimeout)
	defer cancel()
	for {
		reported, err := reportedVersions(ctx)
		if reported == (platformVersions{api: version, agent: version}) {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.Join(fmt.Errorf("%w: want %s, got %+v", errVersions, version, reported), err)
		case <-time.After(platformPoll):
		}
	}
}

// platformVersions is what the API and the worker's agent report.
type platformVersions struct{ api, agent string }

func reportedVersions(ctx context.Context) (platformVersions, error) {
	output, err := locoadm(ctx, "status", "--host", fixtureAPIURL)
	if err != nil {
		return platformVersions{}, err
	}
	var status struct {
		APIVersion string `json:"apiVersion"`
		Clusters   []struct {
			Cluster struct {
				Name         string `json:"name"`
				AgentVersion string `json:"agentVersion"`
			} `json:"cluster"`
		} `json:"clusters"`
	}
	if err = json.Unmarshal(output, &status); err != nil {
		return platformVersions{}, err
	}
	reported := platformVersions{api: status.APIVersion}
	for _, item := range status.Clusters {
		if item.Cluster.Name == installationName {
			reported.agent = item.Cluster.AgentVersion
		}
	}
	return reported, nil
}
