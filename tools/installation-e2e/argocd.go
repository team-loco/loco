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
	argoCollectors  = "component in (agent-collector, statefulset-collector)"
	argoAgent       = "deployment/loco-worker-agent"
	argoPaused      = "argocd.argoproj.io/skip-reconcile"
	argoApproval    = "waiting for pruning confirmation of"
	gitBackend      = "/usr/libexec/git-core/git-http-backend"
	gitAddress      = ":8080"
	exampleGit      = "https://git.example.com/operator/loco.git"
	exampleCharts   = "ghcr.io/team-loco/loco/charts"
	exampleVersion  = "X.Y.Z"
)

// argoCollectorNames are the release and name of every collector of both charts.
var argoCollectorNames = []string{
	"loco-control-plane/cluster-collector", "loco-control-plane/node-collector",
	"loco-worker/cluster-collector", "loco-worker/node-collector", "loco-worker/workload-collector",
}

var (
	errArgoApplications = errors.New("the Argo CD Applications are not Synced and Healthy")
	errArgoSyncedAgain  = errors.New("an Application nobody changed was synced again")
	errArgoPruned       = errors.New("a resource was deleted that must stay")
	errArgoDeletion     = errors.New("deleting the Application left the worker's agent in place")
	errArgoSetup        = errors.New("want one new OpenBao setup Job, finished and without a time to live")
	errArgoCollectors   = errors.New("a new configuration must replace every collector pod")
	errArgoNoCollector  = errors.New("a collector has no pod")
	errArgoPaused       = errors.New("setup ran while Argo CD was paused")
	errArgoConfirm      = errors.New("the control plane's Application deletes without an approval")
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
	if err = checkWithLocoadm(ctx); err != nil {
		return err
	}
	operatorPhase(phaseSourceHTTPS)
	if err = requireServing(ctx, hostname); err != nil {
		return err
	}
	if err = rerunSetup(ctx); err != nil {
		return err
	}
	if err = restartCollectors(ctx); err != nil {
		return err
	}
	settled, err := applications(ctx)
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

// checkWithLocoadm runs locoadm check on the repository's settings and the cluster Argo CD installed Loco on, which
// finds nothing.
func checkWithLocoadm(ctx context.Context) error {
	cmd, stderr := platformCommand(
		ctx,
		"check",
		argoRepository,
		"--release",
		filepath.Join(operatorFiles, "release.json"),
	)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("locoadm check: %w: %s", err, stderr.Bytes())
	}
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
	setup, err := requireNewSetup(ctx, "")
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
	if _, err = requireNewSetup(ctx, setup); err != nil {
		return err
	}
	operatorPhase(phaseReady)
	if err = requireArgoRelease(ctx, platformrelease.LocalVersion, false); err != nil {
		return err
	}
	return requireIdentity(ctx, before)
}

// requireNewSetup requires a single OpenBao setup Job, other than before, that succeeded and has no time to
// live. It returns its UID.
func requireNewSetup(ctx context.Context, before string) (string, error) {
	output, err := kubectl(ctx, "-n", controlNamespace, kubectlGet, "jobs", "--selector", argoSetupLabel, "-o",
		`jsonpath={range .items[*]}{.metadata.uid} {.status.succeeded} {.spec.ttlSecondsAfterFinished}{"\n"}{end}`)
	if err != nil {
		return "", err
	}
	setup, state, _ := strings.Cut(strings.TrimSpace(string(output)), " ")
	if state != "1" || setup == before {
		return "", fmt.Errorf("%w: %s", errArgoSetup, output)
	}
	return setup, nil
}

// rerunSetup runs the setup Job again, first by a commit that changes only that Job, then by deleting the finished one
// while Argo CD is paused.
func rerunSetup(ctx context.Context) error {
	before, err := requireNewSetup(ctx, "")
	if err != nil {
		return err
	}
	if err = changeSettings(ctx, controlPlaneRelease, "openbao: {recovery: {threshold: 4}}"); err != nil {
		return err
	}
	if before, err = requireNewSetup(ctx, before); err != nil {
		return err
	}
	if err = annotate(ctx, controlPlaneRelease, argoPaused+"=true"); err != nil {
		return err
	}
	// A comparison that started before the pause still ends in a sync.
	if err = giveArgoTime(ctx); err != nil {
		return err
	}
	if _, err = kubectl(ctx, "-n", controlNamespace, "delete", "jobs", "--selector", argoSetupLabel); err != nil {
		return err
	}
	// The root Application must leave the annotation in place.
	if err = refreshApplications(ctx); err != nil {
		return err
	}
	if err = giveArgoTime(ctx); err != nil {
		return err
	}
	jobs, err := kubectl(ctx, "-n", controlNamespace, kubectlGet, "jobs", "--selector", argoSetupLabel, "-o", "name")
	if err != nil {
		return err
	}
	if len(jobs) > 0 {
		return errArgoPaused
	}
	if err = annotate(ctx, controlPlaneRelease, argoPaused+"-"); err != nil {
		return err
	}
	return waitApplication(ctx, controlPlaneRelease, func(application argoApplication) bool {
		_, setupErr := requireNewSetup(ctx, before)
		return setupErr == nil && application.settled()
	})
}

// changeSettings merges values into the settings of chart with a commit and waits until Argo CD has applied it.
func changeSettings(ctx context.Context, chart, values string) error {
	if err := chartvalues.Merge(filepath.Join(argoRepository, argoValues, chart+".yaml"), []byte(values)); err != nil {
		return err
	}
	if err := commit(ctx, "Change the settings of "+chart); err != nil {
		return err
	}
	revision, err := git(ctx, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	return waitVersion(ctx, chart, strings.TrimSpace(string(revision)))
}

// restartCollectors changes a setting that every collector of both charts reads and requires new pods for all of them.
func restartCollectors(ctx context.Context) error {
	before, err := collectorPods(ctx)
	if err != nil {
		return err
	}
	found := slices.Compact(slices.Sorted(maps.Values(before)))
	if !slices.Equal(found, argoCollectorNames) {
		return fmt.Errorf("%w: want %v, got %v", errArgoNoCollector, argoCollectorNames, found)
	}
	if err = changeSettings(ctx, controlPlaneRelease, "platformTelemetry: {collectionInterval: 45s}"); err != nil {
		return err
	}
	if err = changeSettings(ctx, workerRelease, "global: {platformTelemetry: {collectionInterval: 45s}}"); err != nil {
		return err
	}
	var after map[string]string
	// An old pod can still be shutting down when Argo CD reports the Application Healthy.
	if err = waitApplication(ctx, workerRelease, func(argoApplication) bool {
		var listErr error
		after, listErr = collectorPods(ctx)
		oldPodLeft := slices.ContainsFunc(slices.Collect(maps.Keys(after)), func(uid string) bool {
			return before[uid] != ""
		})
		replaced := len(after) == len(before) && !oldPodLeft
		return listErr == nil && replaced
	}); err != nil {
		return fmt.Errorf("%w: %v, then %v: %w", errArgoCollectors, before, after, err)
	}
	return nil
}

// collectorPods maps the UID of each collector pod of both charts to its release and name.
func collectorPods(ctx context.Context) (map[string]string, error) {
	output, err := kubectl(ctx, kubectlGet, "pods", "--all-namespaces", "--selector", argoCollectors, "-o",
		`jsonpath={range .items[*]}{.metadata.uid} {.metadata.labels.app\.kubernetes\.io/instance}/`+
			`{.metadata.labels.app\.kubernetes\.io/name}{"\n"}{end}`)
	if err != nil {
		return nil, err
	}
	pods := map[string]string{}
	for line := range strings.Lines(string(output)) {
		uid, collector, _ := strings.Cut(strings.TrimSpace(line), " ")
		pods[uid] = collector
	}
	return pods, nil
}

func annotate(ctx context.Context, application, annotation string) error {
	_, err := kubectl(ctx, "-n", argoNamespace, "annotate", argoResource, application, annotation)
	return err
}

// giveArgoTime waits long enough for Argo CD to act on a change, which takes it seconds.
func giveArgoTime(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Minute):
		return nil
	}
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
	for _, name := range names {
		if err := waitApplication(ctx, name, argoApplication.settled); err != nil {
			return err
		}
	}
	return nil
}

// waitVersion waits until the Application of chart is settled at version, a chart version or a Git commit.
func waitVersion(ctx context.Context, chart, version string) error {
	return waitApplication(ctx, chart, func(application argoApplication) bool {
		return application.settled() && slices.Contains(application.Status.Sync.Revisions, version)
	})
}

// waitApplication waits until done accepts the named Application.
func waitApplication(ctx context.Context, name string, done func(argoApplication) bool) error {
	ctx, cancel := context.WithTimeout(ctx, argoSyncTimeout)
	defer cancel()
	for {
		found, err := applications(ctx)
		if err == nil {
			if done(found[name]) {
				return nil
			}
			err = fmt.Errorf("%w\n%s: %s", errArgoApplications, name, found[name])
		}
		select {
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		case <-time.After(platformPoll):
		}
	}
}

// requireSettled requires every Application Synced without a sync since before.
func requireSettled(ctx context.Context, before map[string]argoApplication) error {
	if err := refreshApplications(ctx); err != nil {
		return err
	}
	if err := giveArgoTime(ctx); err != nil {
		return err
	}
	if err := waitApplications(ctx, slices.Collect(maps.Keys(before))...); err != nil {
		return err
	}
	after, err := applications(ctx)
	if err != nil {
		return err
	}
	for name, application := range after {
		if !application.Status.OperationState.FinishedAt.Equal(before[name].Status.OperationState.FinishedAt) {
			return fmt.Errorf("%w: %s", errArgoSyncedAgain, application)
		}
	}
	return nil
}

// requireKept takes the build namespace out of the worker's settings and requires Argo CD to wait for an approval
// before it deletes the namespace. It then ends the waiting sync. The control plane needs the same option.
func requireKept(ctx context.Context) error {
	path := filepath.Join(argoRepository, argoValues, workerRelease+".yaml")
	if err := chartvalues.Merge(path, []byte("builds: {createNamespace: false}")); err != nil {
		return err
	}
	if err := commit(ctx, "Manage the build namespace elsewhere"); err != nil {
		return err
	}
	namespace := os.Getenv("E2E_BUILD_NAMESPACE")
	if err := waitApplication(ctx, workerRelease, func(application argoApplication) bool {
		message := application.Status.OperationState.Message
		return strings.Contains(message, argoApproval) && strings.Contains(message, "Namespace/"+namespace)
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
	if err := waitApplication(ctx, workerRelease, func(application argoApplication) bool {
		return application.Status.OperationState.Phase == "Failed"
	}); err != nil {
		return err
	}
	options, err := kubectl(ctx, "-n", argoNamespace, kubectlGet, argoResource, controlPlaneRelease,
		"-o", "jsonpath={.spec.syncPolicy.syncOptions}")
	if err != nil {
		return err
	}
	if !strings.Contains(string(options), "Prune=confirm") {
		return errArgoConfirm
	}
	return nil
}

func patchWorker(ctx context.Context, patch string) error {
	_, err := kubectl(ctx, "-n", argoNamespace, "patch", argoResource, workerRelease, "--type=merge", "--patch", patch)
	return err
}

// requireKeptAfterDeletion deletes the worker's Application with everything it applied. Nothing may go before the
// approval, and what the chart keeps must stay after it.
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
	if err := giveArgoTime(ctx); err != nil {
		return err
	}
	if err := requireInPlace(ctx, argoAgent); err != nil {
		return err
	}
	// This fails when the Application is gone.
	approval := "argocd.argoproj.io/deletion-approved=" + time.Now().UTC().Format(time.RFC3339)
	if err := annotate(ctx, workerRelease, approval); err != nil {
		return err
	}
	if _, err := kubectl(ctx, "-n", argoNamespace, "wait", "--for=delete", argoResource+"/"+workerRelease,
		"--timeout="+fixtureReadyTimeout); err != nil {
		return err
	}
	agent, err := kubectl(ctx, "-n", controlNamespace, kubectlGet, argoAgent, "--ignore-not-found", "-o", "name")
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
		found, err := kubectl(ctx, "-n", controlNamespace, kubectlGet, resource, "--ignore-not-found",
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
