package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/uuid"

	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	"github.com/team-loco/loco/internal/rpc"
)

const (
	guideSection = "## Install the charts with other tools\n"
	guideFile    = "installation.md"
	guideCharts  = "/platform/loco/charts"
)

// Text that only one shell block of guideSection contains.
const (
	guideRelease       = "version=X.Y.Z"
	guideNamespaces    = "create namespace cert-manager"
	guidePrerequisites = "upgrade --install envoy-gateway"
	guideControlPlane  = "upgrade --install loco-control-plane"
	guideJoinToken     = "create secret generic loco-agent-join-token"
	guideWorker        = "upgrade --install loco-worker"
	guideRestart       = "rollout restart deployment/loco-control-plane-api"
)

// releaseCRDs are the CRDs the Loco charts upgrade. The worker chart holds Loco's own as templates; the
// control-plane chart runs a Job that applies the ClickHouse operator's.
var releaseCRDs = []string{
	"placements.infra.loco.io",
	"builds.infra.loco.io",
	"clickhouseinstallations.clickhouse.altinity.com",
	"clickhouseinstallationtemplates.clickhouse.altinity.com",
	"clickhousekeeperinstallations.clickhouse-keeper.altinity.com",
	"clickhouseoperatorconfigurations.clickhouse.altinity.com",
}

var (
	errGuideBlocks = errors.New("the installation guide's Helm section has no single block for each step, in order")
	errReleaseCRDs = errors.New("the cluster holds the CRDs of another version")
)

// writeGuide writes the files the guide's commands read and publishes the older version of both Loco charts.
func (f *fixture) writeGuide(ctx context.Context, files string) error {
	for _, source := range []string{
		filepath.Join(f.dir, "release.json"),
		filepath.Join(f.root, "docs", "content", "reference", guideFile),
		filepath.Join(f.root, "manifests", "namespaces", "loco-system.yaml"),
	} {
		data, err := os.ReadFile(source)
		if err != nil {
			return err
		}
		//nolint:gosec // The files are the checkout's and the directory is the run's.
		if err = os.WriteFile(filepath.Join(files, filepath.Base(source)), data, 0600); err != nil {
			return err
		}
	}
	for _, chart := range platformCharts {
		if err := f.publishOlderChart(ctx, chart); err != nil {
			return err
		}
	}
	return nil
}

// publishOlderChart publishes the chart release:local packaged again as baselineChartVersion. It reports that version,
// and every description in its CRDs is that version, which tells its CRDs from the checkout's.
func (f *fixture) publishOlderChart(ctx context.Context, chart string) error {
	directory := filepath.Join(f.dir, "older")
	if err := os.RemoveAll(filepath.Join(directory, chart)); err != nil {
		return err
	}
	if _, err := command(ctx, f.root, nil, helmExecutable, "pull",
		"oci://"+strings.TrimPrefix(f.registryURL, "http://")+guideCharts+"/"+chart,
		"--version", f.version, "--plain-http", "--untar", "--untardir", directory); err != nil {
		return err
	}
	source := filepath.Join(directory, chart)
	paths := []string{filepath.Join(source, "values.yaml")}
	for _, pattern := range []string{"files/crds/*.yaml", "charts/clickhouse/charts/*/crds/*.yaml"} {
		crds, err := filepath.Glob(filepath.Join(source, pattern))
		if err != nil {
			return err
		}
		paths = append(paths, crds...)
	}
	expression := fmt.Sprintf(
		`(.. | select((key == "releaseVersion" or key == "description") and tag == "!!str")) = %q`,
		baselineChartVersion)
	for _, path := range paths {
		if _, err := command(ctx, f.root, nil, "yq", "-i", expression, path); err != nil {
			return err
		}
	}
	_, err := f.publishBaselineChart(ctx, source)
	return err
}

// helmFlow installs the older charts and upgrades them to the checkout's with the commands of the installation guide.
func helmFlow(ctx context.Context, audit *leakAudit) error {
	operatorPhase(phaseControlPlane)
	if err := runGuide(ctx, baselineChartVersion, guideNamespaces, guidePrerequisites); err != nil {
		return err
	}
	if err := provisionIssuer(ctx); err != nil {
		return err
	}
	if err := runGuide(ctx, baselineChartVersion, guideControlPlane); err != nil {
		return err
	}
	if err := configureGatewayDNS(ctx, false); err != nil {
		return err
	}
	operatorPhase(phaseLogin)
	if err := signIn(ctx, approveDeviceCode); err != nil {
		return err
	}
	operatorPhase(phaseWorkers)
	if err := registerWorker(ctx); err != nil {
		return err
	}
	if err := runGuide(ctx, baselineChartVersion, guideJoinToken, guideWorker); err != nil {
		return err
	}
	if err := configureGatewayDNS(ctx, true); err != nil {
		return err
	}
	if err := waitVersions(ctx, baselineChartVersion); err != nil {
		return err
	}
	if err := requireCRDs(ctx, true); err != nil {
		return err
	}
	if err := audit.inspect(ctx, "workers attached"); err != nil {
		return err
	}
	hostname, err := deployFixture(ctx)
	if err != nil {
		return err
	}
	operatorPhase(phaseUpgrade)
	if err = upgradeWithHelm(ctx); err != nil {
		return err
	}
	operatorPhase(phaseSourceHTTPS)
	if err = requireServing(ctx, hostname); err != nil {
		return err
	}
	operatorPhase(phaseSecretChange)
	if err = restartWithGuide(ctx); err != nil {
		return err
	}
	if _, err = deployFixture(ctx); err != nil {
		return err
	}
	fmt.Println("Helm installation passed: both charts installed and upgraded with the guide's commands, apps served.")
	return nil
}

// restartWithGuide changes the API environment and requires the API to use it after the guide's restart commands.
func restartWithGuide(ctx context.Context) error {
	if err := editAPIEnvironment(); err != nil {
		return err
	}
	if err := runGuide(ctx, baselineChartVersion, guideRestart); err != nil {
		return err
	}
	if err := waitPlatformReady(ctx); err != nil {
		return err
	}
	return waitAPIEnvironment(ctx, rpc.ForHost(fixtureAPIURL, "").Config)
}

func upgradeWithHelm(ctx context.Context) error {
	before, err := identitySnapshot(ctx)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(operatorFiles, "release.json"))
	if err != nil {
		return err
	}
	var release struct {
		Version string `json:"version"`
	}
	if err = json.Unmarshal(data, &release); err != nil {
		return err
	}
	if err = runGuide(ctx, release.Version, guidePrerequisites, guideControlPlane, guideWorker); err != nil {
		return err
	}
	operatorPhase(phaseReady)
	if err = waitVersions(ctx, release.Version); err != nil {
		return err
	}
	if err = waitPlatformReady(ctx); err != nil {
		return err
	}
	if err = requireCRDs(ctx, false); err != nil {
		return err
	}
	return requireIdentity(ctx, before)
}

// registerWorker registers the worker as the dashboard does and saves its join token where the guide says.
func registerWorker(ctx context.Context) error {
	api, err := fixtureAPI()
	if err != nil {
		return err
	}
	created, err := api.ClusterAdmin.CreateCluster(ctx, &clusterv1.CreateClusterRequest{
		RequestId: uuid.NewString(),
		Name:      installationName,
		Target: &clusterv1.CreateClusterRequest_NewRegion{NewRegion: &clusterv1.NewRegion{
			Country: "us", Subdivision: "ca",
		}},
	})
	if err != nil {
		return fmt.Errorf("register the worker: %w", err)
	}
	return os.WriteFile(filepath.Join(operatorFiles, "join-token"), []byte(created.GetJoinToken().GetToken()), 0600)
}

// runGuide runs the guide's shell blocks that contain steps for version, after the block that sets their variables. The
// fixture's context, directory and registry take the place of the guide's, and files of the checkout the place of
// downloads.
func runGuide(ctx context.Context, version string, steps ...string) error {
	guide, err := os.ReadFile(filepath.Join(operatorFiles, guideFile))
	if err != nil {
		return err
	}
	_, section, _ := strings.Cut(string(guide), guideSection)
	steps = append([]string{guideRelease}, steps...)
	var found []string
	var script strings.Builder
	// The fixture's registry serves no TLS.
	script.WriteString("helm() { command helm \"$@\" --plain-http; }\n")
	for part := range strings.SplitSeq(section, "```sh\n") {
		block, _, _ := strings.Cut(part, "```")
		for _, step := range steps {
			if strings.Contains(block, step) {
				found = append(found, step)
				script.WriteString(block)
			}
		}
	}
	if !slices.Equal(found, steps) {
		return fmt.Errorf("%w: want %q, found %q", errGuideBlocks, steps, found)
	}
	text := strings.NewReplacer(
		"version=X.Y.Z", "version="+version,
		"context=control-plane", "context=fixture",
		"directory=loco/control-plane", "directory="+installationName,
		"curl -fsSLO https://github.com/team-loco/loco/releases/download/v$version/release.json\n", "",
		"https://raw.githubusercontent.com/team-loco/loco/v$version/manifests/namespaces/", "",
		"oci://ghcr.io/team-loco/loco/charts", "oci://"+registryHost+guideCharts,
	).Replace(script.String())
	cmd := exec.CommandContext(ctx, "sh", "-euo", "pipefail", "-c", text)
	cmd.Dir = operatorFiles
	var output boundedOutput
	cmd.Stdout, cmd.Stderr = &output, &output
	err = cmd.Run()
	if audit, ok := ctx.Value(auditKey{}).(*leakAudit); ok {
		audit.capture(cliStderr, output.Bytes())
	}
	if err != nil {
		return fmt.Errorf("the guide's commands: %w: %s", err, output.Bytes())
	}
	return nil
}

// requireCRDs checks that every CRD in releaseCRDs is the older charts' or, with older false, the checkout's.
func requireCRDs(ctx context.Context, older bool) error {
	output, err := kubectl(ctx, append([]string{kubectlGet, "crds", "--output=json"}, releaseCRDs...)...)
	if err != nil {
		return err
	}
	var list struct {
		Items []json.RawMessage `json:"items"`
	}
	if err = json.Unmarshal(output, &list); err != nil {
		return err
	}
	for index, crd := range list.Items {
		if strings.Contains(string(crd), fmt.Sprintf(`"description": %q`, baselineChartVersion)) != older {
			return fmt.Errorf("%w: %s", errReleaseCRDs, releaseCRDs[index])
		}
	}
	return nil
}
