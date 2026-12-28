package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/team-loco/loco/internal/platformrelease"
)

const (
	fluxNamespace = "flux-system"
	// fluxRepository is the source and the Kustomization that flux bootstrap creates for the operator's repository.
	fluxRepository      = "flux-system"
	fluxInfrastructure  = "infrastructure"
	fluxConfiguration   = "/platform/fixture-config"
	fluxTagControlPlane = "control-plane"
	fluxTagBaseline     = "baseline"
	fluxTagHead         = "head"

	// fluxWait is the longest timeout of the example's Kustomizations.
	fluxWait = "--timeout=30m"
)

// publishRepositories publishes the operator's repository, examples/gitops with the settings and Secrets in directory,
// in the three states it has over time: the control plane at the older charts, a worker beside it, and both at the
// checkout's charts. It then has Flux apply the first.
func (f *fixture) publishRepositories(ctx context.Context, directory string) error {
	for _, chart := range platformCharts {
		if _, err := f.publishChart(ctx, chart, baselineChartVersion); err != nil {
			return err
		}
	}
	repository := filepath.Join(f.dir, "repository")
	if err := os.RemoveAll(repository); err != nil {
		return err
	}
	if err := os.CopyFS(repository, os.DirFS(filepath.Join(f.root, "examples", "gitops"))); err != nil {
		return err
	}
	for source, target := range map[string]string{
		"secrets":                     fluxTagControlPlane,
		controlPlaneRelease + ".yaml": fluxTagControlPlane,
		workerRelease + ".yaml":       "worker",
	} {
		if _, err := command(
			ctx, f.root, nil, "cp", "-R", filepath.Join(directory, source), filepath.Join(repository, target),
		); err != nil {
			return err
		}
	}
	secrets := filepath.Join(repository, fluxTagControlPlane, "secrets")
	registry, err := os.ReadFile(filepath.Join(secrets, "registry.yaml"))
	if err != nil {
		return err
	}
	environment := filepath.Join(secrets, "api-env.yaml")
	if err = replaceInFile(environment, "apiVersion: v1\n", string(registry)+"---\napiVersion: v1\n"); err != nil {
		return err
	}
	if err = replaceInFile(filepath.Join(repository, fluxInfrastructure, "charts.yaml"),
		"url: oci://ghcr.io/team-loco/loco/charts",
		"url: oci://"+registryHost+guideCharts+"\n  insecure: true"); err != nil {
		return err
	}
	cluster := filepath.Join(repository, "clusters", "control-plane")
	for _, name := range []string{fluxInfrastructure, controlPlaneRelease} {
		if err = useFixtureSource(filepath.Join(cluster, name+".yaml")); err != nil {
			return err
		}
	}
	if err = f.publishRepository(ctx, repository, fluxTagControlPlane, baselineChartVersion); err != nil {
		return err
	}
	worker := filepath.Join(cluster, workerRelease+".yaml")
	if err = os.Rename(filepath.Join(repository, "clusters", "worker", workerRelease+".yaml"), worker); err != nil {
		return err
	}
	if err = useFixtureSource(worker); err != nil {
		return err
	}
	if err = f.publishRepository(ctx, repository, fluxTagBaseline, baselineChartVersion); err != nil {
		return err
	}
	if err = f.publishRepository(ctx, repository, fluxTagHead, platformrelease.LocalVersion); err != nil {
		return err
	}
	return f.bootstrapFlux(ctx)
}

// useFixtureSource points a Flux Kustomization at the fixture's OCI artifact.
func useFixtureSource(path string) error {
	return replaceInFile(path, "kind: GitRepository", "kind: OCIRepository")
}

func replaceInFile(path, text, replacement string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	//nolint:gosec // The path is inside the run's directory.
	return os.WriteFile(path, []byte(strings.Replace(string(data), text, replacement, 1)), 0600)
}

// publishRepository sets both Loco charts to version and pushes the repository as tag.
func (f *fixture) publishRepository(ctx context.Context, repository, tag, version string) error {
	for _, directory := range []string{fluxTagControlPlane, "worker"} {
		if _, err := command(ctx, f.root, nil, "yq", "-i", ".spec.chart.spec.version = \""+version+"\"",
			filepath.Join(repository, directory, "release.yaml")); err != nil {
			return err
		}
	}
	_, err := command(ctx, f.root, nil, toolFlux, "push", "artifact",
		"oci://"+strings.TrimPrefix(f.registryURL, "http://")+fluxConfiguration+":"+tag,
		"--path", repository, "--source", f.root, "--revision", tag,
		"--creds", fixtureBuilder+":"+fixturePushPassword, "--insecure-registry")
	return err
}

// bootstrapFlux installs Flux and has it apply clusters/control-plane, as flux bootstrap does.
func (f *fixture) bootstrapFlux(ctx context.Context) error {
	if _, err := command(ctx, f.root, nil, toolFlux, "install"); err != nil {
		return err
	}
	return f.renderFixture(ctx, "flux.yaml", map[string]any{
		"URL": "oci://" + registryHost + fluxConfiguration,
		"Tag": fluxTagControlPlane,
	})
}

// commitRepository has Flux fetch the repository's state at tag, as a push to its branch does.
func commitRepository(ctx context.Context, tag string) error {
	patch, err := json.Marshal(map[string]any{"spec": map[string]any{"ref": map[string]string{"tag": tag}}})
	if err != nil {
		return err
	}
	if _, err = kubectl(ctx, "-n", fluxNamespace, "patch", "ocirepository", fluxRepository,
		"--type=merge", "--patch", string(patch)); err != nil {
		return err
	}
	if _, err = command(ctx, "", nil, toolFlux, "reconcile", "source", "oci", fluxRepository); err != nil {
		return err
	}
	return waitKustomizations(ctx, fluxRepository)
}

// waitKustomizations waits until each Kustomization has applied the fetched repository and its objects are ready.
func waitKustomizations(ctx context.Context, names ...string) error {
	for _, name := range names {
		if _, err := command(ctx, "", nil, toolFlux, "reconcile", "kustomization", name, fluxWait); err != nil {
			return err
		}
	}
	return nil
}
