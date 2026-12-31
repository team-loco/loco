package install

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/team-loco/loco/cmd/internal/starter"
)

// examples is the repository's directory of example installations.
var examples = filepath.Join("..", "..", "..", "examples")

func TestReadDirectoryRefusesFilesItCannotApply(t *testing.T) {
	t.Parallel()
	const values = ControlPlane + ".yaml"
	for name, test := range map[string]struct {
		files map[string]string
		want  string
	}{
		"no values file":    {map[string]string{}, "neither loco-control-plane.yaml nor loco-worker.yaml"},
		"misspelled values": {map[string]string{values: "", "loco-controlplane.yaml": ""}, "no chart Loco installs"},
		"Secret without a namespace": {map[string]string{ //nolint:gosec // a manifest, not a credential
			values: "", "secrets/dns.yaml": "{apiVersion: v1, kind: Secret, metadata: {name: dns}}",
		}, "secrets/dns.yaml: the Secret dns has no namespace"},
		"two values files": {map[string]string{values: "", ControlPlane + ".yml": ""}, "two values files"},
		"Secret in a .yml file": {map[string]string{ //nolint:gosec // a manifest, not a credential
			values: "", "secrets/dns.yml": "{apiVersion: v1, kind: Secret, metadata: {name: dns}}",
		}, "secrets/dns.yml: the Secret dns has no namespace"},
		"another kind": {map[string]string{ //nolint:gosec // a manifest, not a credential
			values: "", "secrets/config.yaml": "{apiVersion: v1, kind: ConfigMap, metadata: {name: config}}",
		}, "ConfigMap config is neither a Namespace nor a Secret"},
		"broken Secret data": {map[string]string{ //nolint:gosec // a manifest, not a credential
			values:             "",
			"secrets/env.yaml": "{apiVersion: v1, kind: Secret, metadata: {name: env, namespace: x}, data: {k: hunter2!}}",
		}, "secrets/env.yaml: the Secret x/env has invalid fields"},
		"broken YAML": {map[string]string{ //nolint:gosec // a manifest, not a credential
			values: "", "secrets/env.yaml": "stringData: {k: hunter2",
		}, "secrets/env.yaml: the file is not valid Kubernetes YAML"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			require.NoError(t, os.Mkdir(filepath.Join(directory, "secrets"), 0700))
			for file, content := range test.files {
				require.NoError(t, os.WriteFile(filepath.Join(directory, file), []byte(content), 0600))
			}
			_, err := ReadDirectory(directory)
			require.ErrorContains(t, err, test.want)
			require.NotContains(t, err.Error(), "hunter2")
		})
	}
}

func TestReadDirectorySkipsTheFilesOfAFluxRepository(t *testing.T) {
	t.Parallel()
	directory, err := ReadDirectory(filepath.Join(examples, "gitops", controlPlaneDirectory))
	require.NoError(t, err)
	require.Contains(t, directory.Values, ControlPlane)
	require.Len(t, directory.Values, 1)

	_, err = ReadDirectory(filepath.Join(examples, "gitops", "clusters", controlPlaneDirectory))
	require.ErrorContains(t, err, "neither loco-control-plane.yaml nor loco-worker.yaml")

	other := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(other, Worker+".yaml"), nil, 0600))
	require.NoError(t, os.WriteFile(filepath.Join(other, "settings.yaml"),
		[]byte("{apiVersion: v1, kind: ConfigMap, metadata: {name: settings}}"), 0600))
	_, err = ReadDirectory(other)
	require.ErrorContains(t, err, "settings.yaml: no chart Loco installs has that name")
}

func TestFindDirectoriesReadsEveryLayout(t *testing.T) {
	t.Parallel()
	argo := t.TempDir()
	require.NoError(t, os.CopyFS(argo, os.DirFS(filepath.Join(examples, "argocd"))))
	require.NoError(t, starter.Init(starter.Options{
		Output: filepath.Join(argo, "loco"), SingleCluster: true, Name: "local",
	}))
	singleFlux := t.TempDir()
	require.NoError(t, os.CopyFS(singleFlux, os.DirFS(filepath.Join(examples, "gitops"))))
	clusters := filepath.Join(singleFlux, "clusters")
	require.NoError(t, os.Rename(
		filepath.Join(
			clusters,
			workerDirectory,
			Worker+".yaml",
		),
		filepath.Join(clusters, controlPlaneDirectory, Worker+".yaml"),
	))
	initialized := filepath.Dir(initialize(t, false))
	require.NoError(t, os.Mkdir(filepath.Join(initialized, ".git"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(initialized, ".git", Worker+".yaml"), nil, 0600))

	for name, test := range map[string]struct {
		root string
		want []string
	}{
		"Flux":                 {filepath.Join(examples, "gitops"), []string{controlPlaneDirectory, workerDirectory}},
		"Flux on one cluster":  {singleFlux, []string{controlPlaneDirectory, workerDirectory}},
		"Argo CD":              {argo, []string{"loco/local"}},
		"locoadm init":         {initialized, []string{controlPlaneDirectory, workerDirectory}},
		"locoadm init, single": {initialize(t, true), []string{"."}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			directories, err := FindDirectories(test.root)
			require.NoError(t, err)
			require.ElementsMatch(t, test.want, slices.Collect(maps.Keys(directories)))
		})
	}

	_, err := FindDirectories(filepath.Join(examples, "argocd"))
	require.ErrorContains(t, err, "holds loco-control-plane.yaml or loco-worker.yaml")
}
