package install

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"

	"github.com/team-loco/loco/cmd/internal/gitops"
)

func TestCheckListsEverySettingInitLeavesUnset(t *testing.T) {
	cluster, release := connect(t), locoRelease(t)
	directory := initialize(t, false)

	err := cluster.Check(t.Context(), directory, release)
	require.EqualError(t, err, `set these values before installing:
loco-control-plane: api.registry.service holds an example.com hostname
loco-control-plane: certManager.issuer.solvers is empty; see `+gitops.SolversURL)

	merge := func(release string, values map[string]any) {
		directory.Values[release] = loader.MergeMaps(directory.Values[release], values)
	}
	merge(ControlPlane, map[string]any{
		"api":         map[string]any{"registry": map[string]any{"service": "registry.loco.test"}},
		"certManager": map[string]any{"issuer": map[string]any{"type": "selfSigned"}},
	})
	require.NoError(t, cluster.Check(t.Context(), directory, release))

	merge(ControlPlane, map[string]any{"ui": map[string]any{replicaCount: "two"}})
	require.ErrorContains(t, cluster.Check(t.Context(), directory, release), replicaCount)
}

func TestPlaceholdersNameThePathOfEachHostname(t *testing.T) {
	t.Parallel()
	require.Equal(
		t,
		[]string{"admins[1]", "nested.url"},
		placeholders("", map[string]any{
			"admins": []any{"admin@loco.test", "admin@example.com"},
			"nested": map[string]any{"url": "https://api.example.com/v1", "other": "example.community"},
			"port":   443,
			"prefix": "myexample.com",
		}),
	)
}

// initialize returns the single-cluster directory locoadm init writes, with the homelab sizing when homelab is set.
func initialize(t *testing.T, homelab bool) Directory {
	t.Helper()
	base := t.TempDir()
	env := filepath.Join(base, "api.env")
	require.NoError(t, os.WriteFile(env, []byte("DATABASE_URL=postgres://fixture\n"), 0600))
	output := filepath.Join(base, "installation")
	require.NoError(t, gitops.Init(gitops.InitOptions{
		Output: output, API: "https://api.loco.test", Web: "https://app.loco.test", Domain: "apps.loco.test",
		Ingest: "ingest.loco.test", Region: "us-ca-1", Admin: "admin@loco.test", APIEnvFile: env,
		SingleCluster: true, Name: "west", Homelab: homelab,
	}))
	directory, err := ReadDirectory(filepath.Join(output, "west"))
	require.NoError(t, err)
	require.Equal(t, "west", directory.Name)
	require.NotEmpty(t, directory.Objects)
	return directory
}

// locoRelease is a release holding this checkout's Loco charts, and small charts for the rest.
func locoRelease(t *testing.T) Release {
	t.Helper()
	release := publish(t, firstVersion, nil)
	server := registryServer(t)
	for _, name := range []string{ControlPlane, Worker} {
		chart, err := loader.LoadDir(filepath.Join("..", "..", "..", "charts", name))
		require.NoError(t, err)
		file, err := chartutil.Save(chart, t.TempDir())
		require.NoError(t, err)
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		release.Artifacts[name] = push(t, server, name, data)
	}
	return release
}
