package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	registryname "github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/team-loco/loco/tools/internal/chartvalues"
)

const (
	// installationName is the directory locoadm init writes and the name of the cluster it configures.
	installationName    = "installation"
	controlPlaneRelease = "loco-control-plane"
	workerRelease       = "loco-worker"
	// The baseline is one minor version behind the head, the furthest a worker may trail the control plane.
	baselineVersion = "0.1.0"
	headVersion     = "0.2.0"
)

// platformCharts are the Loco charts in the order an operator installs them.
var platformCharts = []string{controlPlaneRelease, workerRelease}

var errReleaseArtifacts = errors.New("fixture release has no artifacts")

// prepareInstallation writes what the operator pod installs from: the directory of locoadm init with the fixture's
// overrides and Secrets, and the release files of the checkout and of the version before it.
func (f *fixture) prepareInstallation(ctx context.Context, allowances []map[string]any) error {
	files := f.operatorFiles()
	if err := os.RemoveAll(files); err != nil {
		return err
	}
	if err := f.initialize(ctx, files); err != nil {
		return err
	}
	directory := filepath.Join(files, installationName)
	for _, release := range platformCharts {
		values, err := f.releaseOverrides(release, allowances)
		if err != nil {
			return err
		}
		if err = chartvalues.Merge(filepath.Join(directory, release+".yaml"), values); err != nil {
			return err
		}
	}
	if f.dockerHubMirror != "" {
		if err := chartvalues.Merge(filepath.Join(directory, "loco-worker.yaml"), f.mirrorValues()); err != nil {
			return err
		}
	}
	environment, err := f.apiEnvironment()
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(directory, "secrets", "api-env.yaml"), environment, 0600); err != nil {
		return err
	}
	secrets, err := f.registrySecrets()
	if err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(directory, "secrets", "registry.yaml"), secrets, 0600); err != nil {
		return err
	}
	switch f.tool {
	case toolHelm:
		return f.writeGuide(ctx, files)
	case toolFlux:
		if err = f.writeCheckoutRelease(files); err != nil {
			return err
		}
		return f.publishRepositories(ctx, directory)
	default:
		return f.writeReleases(ctx, files)
	}
}

// operatorFiles is the host's copy of what the operator pod holds at operatorFiles.
func (f *fixture) operatorFiles() string { return filepath.Join(f.dir, "operator") }

// writeCheckoutRelease copies release:local's release.json, which checkoutVersion reads, to files.
func (f *fixture) writeCheckoutRelease(files string) error {
	data, err := os.ReadFile(filepath.Join(f.dir, "release.json"))
	if err != nil {
		return err
	}
	//nolint:gosec // The directory is the run's.
	return os.WriteFile(filepath.Join(files, "release.json"), data, 0600)
}

// writeReleases writes head.json and baseline.json, a release and the one before it. Both install the checkout's
// charts and images.
func (f *fixture) writeReleases(ctx context.Context, files string) error {
	data, err := os.ReadFile(filepath.Join(f.dir, "release.json"))
	if err != nil {
		return err
	}
	var manifest map[string]any
	if err = json.Unmarshal(data, &manifest); err != nil {
		return err
	}
	artifacts, ok := manifest["artifacts"].(map[string]any)
	if !ok {
		return errReleaseArtifacts
	}
	for file, version := range map[string]string{"head.json": headVersion, "baseline.json": baselineVersion} {
		manifest["version"] = version
		for _, chart := range platformCharts {
			if artifacts[chart], err = f.publishChart(ctx, chart, version); err != nil {
				return err
			}
		}
		if err = writeRelease(filepath.Join(files, file), manifest); err != nil {
			return err
		}
	}
	return nil
}

func writeRelease(path string, manifest map[string]any) error {
	data, err := json.Marshal(manifest)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0600)
}

// publishChart publishes the Loco chart release:local packaged again as version. Its components report that version,
// and every description in its CRDs is that version, which tells its CRDs from another version's.
func (f *fixture) publishChart(ctx context.Context, chart, version string) (string, error) {
	registry := strings.TrimPrefix(f.registryURL, "http://")
	directory := filepath.Join(f.dir, "charts", version)
	source := filepath.Join(directory, chart)
	if err := os.RemoveAll(source); err != nil {
		return "", err
	}
	if _, err := command(ctx, f.root, nil, helmExecutable, "pull", "oci://"+registry+"/platform/loco/charts/"+chart,
		"--version", f.version, "--plain-http", "--untar", "--untardir", directory); err != nil {
		return "", err
	}
	paths := []string{filepath.Join(source, "values.yaml")}
	for _, pattern := range []string{"files/crds/*.yaml", "charts/clickhouse/charts/*/crds/*.yaml"} {
		crds, err := filepath.Glob(filepath.Join(source, pattern))
		if err != nil {
			return "", err
		}
		paths = append(paths, crds...)
	}
	expression := fmt.Sprintf(
		`(.. | select((key == "releaseVersion" or key == "description") and tag == "!!str")) = %q`, version)
	for _, path := range paths {
		if _, err := command(ctx, f.root, nil, "yq", "-i", expression, path); err != nil {
			return "", err
		}
	}
	if _, err := command(ctx, f.root, nil, helmExecutable, "package", source,
		"--version", version, "--destination", f.dir); err != nil {
		return "", err
	}
	if _, err := command(ctx, f.root, nil, helmExecutable, "push",
		filepath.Join(f.dir, chart+"-"+version+".tgz"), "oci://"+registry+"/platform/loco/charts",
		"--plain-http", "--username", fixtureBuilder, "--password", fixturePushPassword); err != nil {
		return "", err
	}
	tag, err := registryname.NewTag(registry + "/platform/loco/charts/" + chart + ":" + version)
	if err != nil {
		return "", err
	}
	published, err := remote.Head(tag, remote.WithContext(ctx), remote.WithAuth(fixtureRegistryAuth()))
	if err != nil {
		return "", err
	}
	return registryHost + "/platform/loco/charts/" + chart + "@" + published.Digest.String(), nil
}

// initialize runs locoadm init for the fixture's single cluster.
func (f *fixture) initialize(ctx context.Context, output string) error {
	_, err := command(ctx, f.root, nil, "go",
		"-C", "cmd", "run", "./locoadm", "init", "--single-cluster", "--name", installationName, outputFlag, output)
	return err
}

func (f *fixture) overrides() string {
	return filepath.Join(f.root, "tests", "e2e", "fixtures", "installation", "values")
}

func (f *fixture) releaseOverrides(release string, allowances []map[string]any) ([]byte, error) {
	return renderFixtureFile(filepath.Join(f.overrides(), release+".yaml"), map[string]any{
		"PrivateEgress": allowances,
		"AppDomains":    []string{fixtureAppsDomain, fixtureOtherAppsDomain},
	})
}

// apiEnvironment is the Secret of the API's environment.
func (f *fixture) apiEnvironment() ([]byte, error) {
	return os.ReadFile(filepath.Join(f.overrides(), "api-env.yaml"))
}

func (f *fixture) registrySecrets() ([]byte, error) {
	return renderFixtureFile(filepath.Join(f.overrides(), "secrets.yaml"), map[string]any{
		"PushAuth": base64.StdEncoding.EncodeToString([]byte(fixtureBuilder + ":" + fixturePushPassword)),
		"PullAuth": base64.StdEncoding.EncodeToString([]byte("nodes:loco-dev-nodes")),
	})
}

// mirrorValues has the worker's BuildKit pull Docker Hub images through the Docker Hub mirror.
func (f *fixture) mirrorValues() []byte {
	return fmt.Appendf(nil, `builds:
  buildkitdConfig: |
    [registry."docker.io"]
      mirrors = [%[1]q]
    [registry.%[1]q]
      http = true
`, f.dockerHubMirror)
}
