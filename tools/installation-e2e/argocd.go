package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/http/cgi" //nolint:gosec // The flagged vulnerability is in Go before 1.6.3.
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/team-loco/loco/internal/platformrelease"
	"github.com/team-loco/loco/tools/internal/chartvalues"
)

const (
	argoNamespace   = "argocd"
	argoResource    = "applications.argoproj.io"
	argoManifests   = "/fixture/argocd.yaml"
	argoRepository  = "/tmp/argocd-repository"
	argoApps        = "apps"
	argoValues      = "loco/local"
	argoRoot        = "loco"
	argoSyncTimeout = 15 * time.Minute
	argoPrerequired = "cert-manager"
	argoGateway     = "envoy-gateway"
	argoSetupLabel  = "app=loco-control-plane-openbao-setup"
	argoApproval    = "waiting for pruning confirmation of"
	gitBackend      = "/usr/libexec/git-core/git-http-backend"
	gitAddress      = ":8080"
	exampleGit      = "https://git.example.com/operator/loco.git"
	exampleCharts   = "ghcr.io/team-loco/loco/charts"
	exampleVersion  = "X.Y.Z"
)

var (
	errArgoApplications = errors.New("the Argo CD Applications are not Synced and Healthy")
	errArgoSyncedAgain  = errors.New("an Application nobody changed was synced again")
	errArgoPruned       = errors.New("a kept resource was deleted")
	errArgoDeletion     = errors.New("deleting the Application left the worker's agent in place")
	errArgoSetup        = errors.New("no new OpenBao setup Job completed")
)

// writeArgoRepository writes the Git repository the Argo CD guide describes: the example's Applications with the
// fixture's addresses and the older version of the Loco charts, and the values files.
func (f *fixture) writeArgoRepository(files string) error {
	repository := filepath.Join(files, argoNamespace)
	example := filepath.Join(f.root, "examples", argoNamespace)
	if err := os.CopyFS(repository, os.DirFS(example)); err != nil {
		return err
	}
	manifests, err := filepath.Glob(filepath.Join(repository, argoApps, "*.yaml"))
	if err != nil {
		return err
	}
	for _, path := range manifests {
		if err = replaceInFile(path, exampleCharts, registryHost+guideCharts); err != nil {
			return err
		}
		if err = replaceInFile(path, exampleVersion, baselineChartVersion); err != nil {
			return err
		}
	}
	// The fixture's registry serves no TLS.
	if err = replaceInFile(filepath.Join(repository, argoApps, "repository.yaml"),
		"enableOCI:", "insecureOCIForceHttp: \"true\"\n  enableOCI:"); err != nil {
		return err
	}
	values := filepath.Join(repository, argoValues)
	if err = os.MkdirAll(values, 0700); err != nil {
		return err
	}
	for _, chart := range platformCharts {
		data, readErr := os.ReadFile(filepath.Join(files, installationName, chart+".yaml"))
		if readErr != nil {
			return readErr
		}
		//nolint:gosec // The files are the checkout's and the directory is the run's.
		if err = os.WriteFile(filepath.Join(values, chart+".yaml"), data, 0600); err != nil {
			return err
		}
	}
	return nil
}

// argoFlow installs the older charts through Argo CD from a Git repository and upgrades them with commits.
func argoFlow(ctx context.Context, audit *leakAudit) error {
	operatorPhase(phaseControlPlane)
	stop, err := installArgo(ctx)
	if err != nil {
		return err
	}
	defer stop()
	// The guide's namespaces and Secrets come first.
	if err = runGuide(ctx, baselineChartVersion, guideNamespaces); err != nil {
		return err
	}
	if _, err = kubectl(ctx, "apply", "-f", filepath.Join(argoRepository, "root.yaml")); err != nil {
		return err
	}
	if err = waitApplications(ctx, argoPrerequired); err != nil {
		return err
	}
	if err = provisionIssuer(ctx); err != nil {
		return err
	}
	if err = waitApplications(ctx, argoGateway, controlPlaneRelease); err != nil {
		return err
	}
	if err = configureGatewayDNS(ctx, false); err != nil {
		return err
	}
	operatorPhase(phaseLogin)
	if err = signIn(ctx, approveDeviceCode); err != nil {
		return err
	}
	operatorPhase(phaseWorkers)
	if err = registerWorker(ctx); err != nil {
		return err
	}
	if err = runGuide(ctx, baselineChartVersion, guideJoinToken); err != nil {
		return err
	}
	if err = configureGatewayDNS(ctx, true); err != nil {
		return err
	}
	if err = requireArgoRelease(ctx, baselineChartVersion, true); err != nil {
		return err
	}
	if err = audit.inspect(ctx, "workers attached"); err != nil {
		return err
	}
	hostname, err := deployFixture(ctx)
	if err != nil {
		return err
	}
	operatorPhase(phaseUpgrade)
	if err = upgradeWithArgo(ctx); err != nil {
		return err
	}
	operatorPhase(phaseSourceHTTPS)
	if err = requireServing(ctx, hostname); err != nil {
		return err
	}
	if err = rerunSetup(ctx); err != nil {
		return err
	}
	settled, err := syncTimes(ctx)
	if err != nil {
		return err
	}
	if _, err = deployFixture(ctx); err != nil {
		return err
	}
	operatorPhase(phaseReady)
	if err = requireSettled(ctx, settled); err != nil {
		return err
	}
	if err = requireKept(ctx); err != nil {
		return err
	}
	if err = requireKeptAfterDeletion(ctx); err != nil {
		return err
	}
	fmt.Println("Argo CD installation passed: installed and upgraded from Git, stayed Synced, apps served.")
	return nil
}

// installArgo installs Argo CD and serves the Git repository over HTTP until the returned function is called.
func installArgo(ctx context.Context) (func(), error) {
	if _, err := kubectl(ctx, clusterCreateCommand, "namespace", argoNamespace); err != nil {
		return nil, err
	}
	if _, err := kubectl(ctx, "apply", "--server-side", "-n", argoNamespace, "-f", argoManifests); err != nil {
		return nil, err
	}
	if err := os.CopyFS(argoRepository, os.DirFS(filepath.Join(operatorFiles, argoNamespace))); err != nil {
		return nil, err
	}
	manifests, err := filepath.Glob(filepath.Join(argoRepository, argoApps, "*.yaml"))
	if err != nil {
		return nil, err
	}
	for _, path := range append(manifests, filepath.Join(argoRepository, "root.yaml")) {
		if err = replaceInFile(path, exampleGit, "http://"+os.Getenv("POD_IP")+gitAddress+"/.git"); err != nil {
			return nil, err
		}
	}
	if _, err = git(ctx, "init", "--initial-branch=main"); err != nil {
		return nil, err
	}
	if err = commit(ctx, "Install Loco"); err != nil {
		return nil, err
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", gitAddress)
	if err != nil {
		return nil, err
	}
	server := &http.Server{
		ReadHeaderTimeout: time.Minute,
		Handler: &cgi.Handler{
			Path: gitBackend,
			Env:  []string{"GIT_PROJECT_ROOT=" + argoRepository, "GIT_HTTP_EXPORT_ALL=1"},
		},
	}
	go func() {
		if serveErr := server.Serve(listener); !errors.Is(serveErr, http.ErrServerClosed) {
			fmt.Fprintln(os.Stderr, "Git server:", serveErr)
		}
	}()
	return func() {
		if closeErr := server.Close(); closeErr != nil {
			fmt.Fprintln(os.Stderr, "Git server:", closeErr)
		}
	}, nil
}

func git(ctx context.Context, args ...string) ([]byte, error) {
	return command(ctx, argoRepository, nil, "git",
		append([]string{"-c", "user.name=operator", "-c", "user.email=operator@example.com"}, args...)...)
}

// commit commits the repository and has Argo CD read it without waiting for its next poll.
func commit(ctx context.Context, message string) error {
	if _, err := git(ctx, "add", "--all"); err != nil {
		return err
	}
	if _, err := git(ctx, "commit", "--message", message); err != nil {
		return err
	}
	return refreshApplications(ctx)
}

func refreshApplications(ctx context.Context) error {
	_, err := kubectl(ctx, "-n", argoNamespace, "annotate", argoResource, "--all", "--overwrite",
		"argocd.argoproj.io/refresh=hard")
	return err
}

// upgradeWithArgo changes the version of the control plane, then of the worker, each in its own commit.
func upgradeWithArgo(ctx context.Context) error {
	before, err := identitySnapshot(ctx)
	if err != nil {
		return err
	}
	setup, err := setupJob(ctx)
	if err != nil {
		return err
	}
	for _, chart := range platformCharts {
		path := filepath.Join(argoRepository, argoApps, chart+".yaml")
		if err = replaceInFile(path, baselineChartVersion, platformrelease.LocalVersion); err != nil {
			return err
		}
		if err = commit(ctx, "Upgrade "+chart); err != nil {
			return err
		}
		if err = waitVersion(ctx, chart, platformrelease.LocalVersion); err != nil {
			return err
		}
	}
	if err = requireNewSetup(ctx, setup); err != nil {
		return err
	}
	operatorPhase(phaseReady)
	if err = requireArgoRelease(ctx, platformrelease.LocalVersion, false); err != nil {
		return err
	}
	return requireIdentity(ctx, before)
}

// setupJob is the UID of the only OpenBao setup Job, which must have succeeded.
func setupJob(ctx context.Context) (string, error) {
	output, err := kubectl(ctx, "-n", controlNamespace, kubectlGet, "jobs", "--selector", argoSetupLabel,
		"-o", `jsonpath={range .items[*]}{.metadata.uid} {.status.succeeded}{"\n"}{end}`)
	if err != nil {
		return "", err
	}
	uid, succeeded, _ := strings.Cut(strings.TrimSpace(string(output)), " ")
	if succeeded != "1" {
		return "", fmt.Errorf("%w: %s", errArgoSetup, output)
	}
	return uid, nil
}

// requireNewSetup requires a setup Job other than before to have succeeded.
func requireNewSetup(ctx context.Context, before string) error {
	setup, err := setupJob(ctx)
	if err != nil {
		return err
	}
	if setup == before {
		return errArgoSetup
	}
	return nil
}

// rerunSetup runs the setup Job again, first by a commit that changes only that Job, then by deleting the finished one.
func rerunSetup(ctx context.Context) error {
	before, err := setupJob(ctx)
	if err != nil {
		return err
	}
	settings := filepath.Join(argoRepository, argoValues, controlPlaneRelease+".yaml")
	if err = chartvalues.Merge(settings, []byte("openbao: {recovery: {threshold: 4}}")); err != nil {
		return err
	}
	if err = commit(ctx, "Change the setup Job"); err != nil {
		return err
	}
	revision, err := git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	if err = waitVersion(ctx, controlPlaneRelease, strings.TrimSpace(string(revision))); err != nil {
		return err
	}
	if err = requireNewSetup(ctx, before); err != nil {
		return err
	}
	if before, err = setupJob(ctx); err != nil {
		return err
	}
	if _, err = kubectl(ctx, "-n", controlNamespace, "delete", "jobs", "--selector", argoSetupLabel); err != nil {
		return err
	}
	return waitArgo(ctx, func(found map[string]argoApplication) []string {
		if found[controlPlaneRelease].settled() && requireNewSetup(ctx, before) == nil {
			return nil
		}
		return []string{controlPlaneRelease}
	})
}

// requireArgoRelease checks that every Application, component and CRD is at version.
func requireArgoRelease(ctx context.Context, version string, older bool) error {
	for _, chart := range platformCharts {
		if err := waitVersion(ctx, chart, version); err != nil {
			return err
		}
	}
	if err := waitApplications(ctx, argoRoot, argoPrerequired, argoGateway); err != nil {
		return err
	}
	if err := waitVersions(ctx, version); err != nil {
		return err
	}
	if err := waitPlatformReady(ctx); err != nil {
		return err
	}
	return requireCRDs(ctx, older)
}

type argoApplication struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Status struct {
		Sync struct {
			Status    string   `json:"status"`
			Revisions []string `json:"revisions"`
		} `json:"sync"`
		Health struct {
			Status  string `json:"status"`
			Message string `json:"message"`
		} `json:"health"`
		Conditions []struct {
			Message string `json:"message"`
		} `json:"conditions"`
		OperationState struct {
			Phase      string    `json:"phase"`
			Message    string    `json:"message"`
			FinishedAt time.Time `json:"finishedAt"`
		} `json:"operationState"`
		Resources []struct {
			Kind            string `json:"kind"`
			Name            string `json:"name"`
			Status          string `json:"status"`
			RequiresPruning bool   `json:"requiresPruning"`
		} `json:"resources"`
	} `json:"status"`
}

func (a argoApplication) settled() bool {
	inStep := a.Status.Sync.Status == "Synced" && a.Status.OperationState.Phase == snapshotSucceeded
	return inStep && a.Status.Health.Status == "Healthy"
}

// String describes why the Application is not settled.
func (a argoApplication) String() string {
	var drifted []string
	for _, resource := range a.Status.Resources {
		if resource.Status == "OutOfSync" {
			drifted = append(drifted, resource.Kind+"/"+resource.Name)
		}
	}
	return fmt.Sprintf("%s at %v: %s, %s (%s), sync %s: %s; conditions %v; out of sync: %s", a.Metadata.Name,
		a.Status.Sync.Revisions, a.Status.Sync.Status, a.Status.Health.Status, a.Status.Health.Message,
		a.Status.OperationState.Phase, a.Status.OperationState.Message, a.Status.Conditions,
		strings.Join(drifted, " "))
}

func applications(ctx context.Context) (map[string]argoApplication, error) {
	output, err := kubectl(ctx, "-n", argoNamespace, kubectlGet, argoResource, "-o", "json")
	if err != nil {
		return nil, err
	}
	var list struct {
		Items []argoApplication `json:"items"`
	}
	if err = json.Unmarshal(output, &list); err != nil {
		return nil, err
	}
	found := map[string]argoApplication{}
	for _, item := range list.Items {
		found[item.Metadata.Name] = item
	}
	return found, nil
}

// waitApplications waits until Argo CD reports each named Application Synced and Healthy.
func waitApplications(ctx context.Context, names ...string) error {
	return waitArgo(ctx, func(found map[string]argoApplication) []string {
		return slices.DeleteFunc(slices.Clone(names), func(name string) bool { return found[name].settled() })
	})
}

// waitVersion waits until the Application of chart is settled at version, a chart version or a Git commit.
func waitVersion(ctx context.Context, chart, version string) error {
	return waitArgo(ctx, func(found map[string]argoApplication) []string {
		if application := found[chart]; application.settled() &&
			slices.Contains(application.Status.Sync.Revisions, version) {
			return nil
		}
		return []string{chart}
	})
}

// waitArgo waits until pending names no Application.
func waitArgo(ctx context.Context, pending func(map[string]argoApplication) []string) error {
	ctx, cancel := context.WithTimeout(ctx, argoSyncTimeout)
	defer cancel()
	for {
		found, err := applications(ctx)
		if err == nil {
			names := pending(found)
			if len(names) == 0 {
				return nil
			}
			err = errArgoApplications
			for _, name := range names {
				err = fmt.Errorf("%w\n%s: %s", err, name, found[name])
			}
		}
		select {
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		case <-time.After(platformPoll):
		}
	}
}

// syncTimes is when Argo CD last synced each Application.
func syncTimes(ctx context.Context) (map[string]time.Time, error) {
	found, err := applications(ctx)
	if err != nil {
		return nil, err
	}
	times := map[string]time.Time{}
	for name, application := range found {
		times[name] = application.Status.OperationState.FinishedAt
	}
	return times, nil
}

// requireSettled requires every Application Synced without a sync after the times in settled.
func requireSettled(ctx context.Context, settled map[string]time.Time) error {
	if err := refreshApplications(ctx); err != nil {
		return err
	}
	// Argo CD starts a sync within seconds of finding drift.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Minute):
	}
	if err := waitApplications(ctx, slices.Collect(maps.Keys(settled))...); err != nil {
		return err
	}
	times, err := syncTimes(ctx)
	if err != nil {
		return err
	}
	if !maps.Equal(times, settled) {
		return fmt.Errorf("%w: %v, then %v", errArgoSyncedAgain, settled, times)
	}
	return nil
}

// requireKept takes the build namespace out of the worker's settings and requires Argo CD to wait for an approval
// before it deletes the namespace. It then ends the waiting sync.
func requireKept(ctx context.Context) error {
	path := filepath.Join(argoRepository, argoValues, workerRelease+".yaml")
	if err := chartvalues.Merge(path, []byte("builds: {createNamespace: false}")); err != nil {
		return err
	}
	if err := commit(ctx, "Manage the build namespace elsewhere"); err != nil {
		return err
	}
	namespace := os.Getenv("E2E_BUILD_NAMESPACE")
	if err := waitArgo(ctx, func(found map[string]argoApplication) []string {
		message := found[workerRelease].Status.OperationState.Message
		if strings.Contains(message, argoApproval) && strings.Contains(message, "Namespace/"+namespace) {
			return nil
		}
		return []string{workerRelease}
	}); err != nil {
		return err
	}
	if err := requireInPlace(ctx, "namespace/"+namespace); err != nil {
		return err
	}
	// argocd app terminate-op makes the same change.
	if err := patchWorker(ctx, `{"status": {"operationState": {"phase": "Terminating"}}}`); err != nil {
		return err
	}
	return waitArgo(ctx, func(found map[string]argoApplication) []string {
		if found[workerRelease].Status.OperationState.Phase == "Failed" {
			return nil
		}
		return []string{workerRelease}
	})
}

func patchWorker(ctx context.Context, patch string) error {
	_, err := kubectl(ctx, "-n", argoNamespace, "patch", argoResource, workerRelease, "--type=merge", "--patch", patch)
	return err
}

// requireKeptAfterDeletion deletes the worker's Application with everything it applied, approves that, and requires
// what the chart keeps to stay.
func requireKeptAfterDeletion(ctx context.Context) error {
	// The root Application would create the worker's again.
	if _, err := kubectl(ctx, "-n", argoNamespace, "delete", argoResource, argoRoot); err != nil {
		return err
	}
	if err := patchWorker(
		ctx, `{"metadata": {"finalizers": ["resources-finalizer.argocd.argoproj.io"]}}`,
	); err != nil {
		return err
	}
	if _, err := kubectl(ctx, "-n", argoNamespace, "delete", argoResource, workerRelease, "--wait=false"); err != nil {
		return err
	}
	if _, err := kubectl(ctx, "-n", argoNamespace, "annotate", argoResource, workerRelease,
		"argocd.argoproj.io/deletion-approved="+time.Now().UTC().Format(time.RFC3339)); err != nil {
		return err
	}
	if _, err := kubectl(ctx, "-n", argoNamespace, "wait", "--for=delete", argoResource+"/"+workerRelease,
		"--timeout="+fixtureReadyTimeout); err != nil {
		return err
	}
	agent, err := kubectl(ctx, "-n", controlNamespace, kubectlGet, "deployment", "loco-worker-agent",
		"--ignore-not-found", "-o", "name")
	if err != nil {
		return err
	}
	if len(agent) > 0 {
		return errArgoDeletion
	}
	return requireInPlace(ctx, "namespace/"+os.Getenv("E2E_BUILD_NAMESPACE"), "namespace/loco-obs",
		"namespace/loco-obs-node", "crd/placements.infra.loco.io", "crd/builds.infra.loco.io")
}

// requireInPlace checks that every resource exists and is not being deleted.
func requireInPlace(ctx context.Context, resources ...string) error {
	for _, resource := range resources {
		found, err := kubectl(ctx, kubectlGet, resource, "--ignore-not-found",
			"-o", "jsonpath={.metadata.name} {.metadata.deletionTimestamp}")
		if err != nil {
			return err
		}
		name, deleted, _ := strings.Cut(string(found), " ")
		if name == "" || deleted != "" {
			return fmt.Errorf("%w: %s", errArgoPruned, resource)
		}
	}
	return nil
}
