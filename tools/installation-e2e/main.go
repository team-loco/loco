package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	suiteName      = "installation-e2e"
	cleanupTimeout = 2 * time.Minute
	hostTimeout    = 75 * time.Minute
)

var (
	errSuiteTimeout   = errors.New("installation suite timeout must be positive")
	errSuiteDirectory = errors.New("run the installation suite from the repository root")
	errSuiteFilters   = errors.New("installation suite accepts no test filters")
	errSuiteOptions   = errors.New("invalid installation suite options")
)

const (
	toolLocoadm = "locoadm"
	toolFlux    = "flux"
	toolHelm    = "helm"
	toolArgo    = "argocd"
)

// flows holds the operator's acceptance flow for each tool that installs and upgrades Loco.
var flows = map[string]func(context.Context, *leakAudit) error{
	toolLocoadm: clientFlow,
	toolFlux:    fluxFlow,
	toolHelm:    helmFlow,
	toolArgo:    argoFlow,
}

func main() {
	if checkErr := run(); checkErr != nil {
		fmt.Fprintln(os.Stderr, checkErr)
		os.Exit(1)
	}
}

func run() error {
	if name := filepath.Base(os.Args[0]); name == helmExecutable || name == kubectlExecutable {
		return auditExecutable()
	}
	options := flag.NewFlagSet(suiteName, flag.ContinueOnError)
	options.SetOutput(io.Discard)
	client := options.Bool("client", false, "Run operator acceptance inside the fixture pod")
	tool := options.String("tool", toolLocoadm, "What installs and upgrades Loco: locoadm, flux, helm or argocd")
	keep := options.Bool("no-teardown", false, "Keep this suite's kind cluster for inspection")
	skip := options.Bool("skip-build", false, "Reuse this suite's built images and binaries")
	timeout := options.Duration("timeout", hostTimeout, "Maximum duration of host setup and acceptance")
	if checkErr := options.Parse(os.Args[1:]); checkErr != nil {
		return errSuiteOptions
	}
	if options.NArg() != 0 {
		return errSuiteFilters
	}
	flow, ok := flows[*tool]
	if !ok {
		return errSuiteOptions
	}
	if *timeout <= 0 {
		return errSuiteTimeout
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *client {
		return auditedAcceptance(ctx, flow)
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	if _, checkErr := os.Stat(filepath.Join(root, "mise.toml")); checkErr != nil {
		return errSuiteDirectory
	}
	fixture, err := newFixture(ctx, root, *skip, *tool, os.Getenv("E2E_IMAGES"), os.Getenv("DOCKER_HUB_MIRROR"))
	if err != nil {
		return err
	}
	return execute(ctx, fixture.acceptance, func(ctx context.Context) error {
		return fixture.cleanup(ctx, *keep)
	})
}

func execute(ctx context.Context, acceptance, cleanup func(context.Context) error) (err error) {
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		err = errors.Join(err, cleanup(cleanupCtx))
	}()
	return acceptance(ctx)
}

func command(ctx context.Context, dir string, input []byte, program string, args ...string) ([]byte, error) {
	// #nosec G702 -- callers select executables and argv; the CLI flag only sets the context deadline.
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir = dir
	if input != nil {
		cmd.Stdin = bytes.NewReader(input)
	}
	privateOutput := secretManifestOutput(program, args)
	var out []byte
	var err error
	if audit, ok := ctx.Value(auditKey{}).(*leakAudit); ok && (program == locoadmExecutable || program == "loco") {
		var stdout, stderr boundedOutput
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err = cmd.Run()
		if !privateOutput {
			audit.capture(cliStdout, stdout.Bytes())
		}
		audit.capture(cliStderr, stderr.Bytes())
		if err != nil && program == locoadmExecutable && len(args) > 0 && args[0] == "verify" {
			category := verificationFailureUnknown
			if !stderr.exceeded {
				category = classifyVerificationFailure(stderr.Bytes())
			}
			_, writeErr := fmt.Fprintln(os.Stderr, verificationFailurePrefix+category)
			err = errors.Join(err, writeErr)
		}
		out = stdout.Bytes()
		if !privateOutput {
			out = append(out, stderr.Bytes()...)
		}
		if stdout.exceeded || stderr.exceeded {
			audit.mu.Lock()
			audit.exceed("one command printed more than the limit")
			audit.mu.Unlock()
		}
	} else if privateOutput {
		out, err = cmd.Output()
	} else {
		out, err = cmd.CombinedOutput()
	}
	if err != nil && program == "flux" {
		// Flux arguments name objects and artifact references, never credentials.
		return nil, fmt.Errorf("flux %s failed: %w", strings.Join(args, " "), err)
	}
	if err != nil {
		return nil, fmt.Errorf("%s failed: %w", program, err)
	}
	return out, nil
}

const (
	locoadmExecutable    = "locoadm"
	clusterCreateCommand = "create"
	secretOutputFormat   = "secret"
	outputFlag           = "--output"
)

// Secret manifests are requested payloads, kept separate from diagnostic output.
func secretManifestOutput(program string, args []string) bool {
	if program != locoadmExecutable || len(args) < 4 || args[0] != "cluster" ||
		(args[1] != clusterCreateCommand && args[1] != "join-token") {
		return false
	}
	for i := 2; i+1 < len(args); i++ {
		if (args[i] == "-o" || args[i] == outputFlag) && args[i+1] == secretOutputFormat {
			return true
		}
	}
	return false
}
