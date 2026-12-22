package install_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"

	"github.com/team-loco/loco/cmd/internal/install"
	"github.com/team-loco/loco/cmd/locoadm/upgrade"
)

// upgradeCommand runs locoadm upgrade against the test cluster and returns its output.
func upgradeCommand(t *testing.T, release install.Release, args ...string) (string, error) {
	t.Helper()
	data, err := json.Marshal(release)
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "release.json")
	require.NoError(t, os.WriteFile(file, data, 0600))
	root := &cobra.Command{Use: "locoadm", SilenceErrors: true, SilenceUsage: true}
	root.AddCommand(upgrade.Command())
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs(append([]string{"upgrade", "--kube-context", install.TestContext, "--release", file}, args...))
	err = root.ExecuteContext(t.Context())
	return out.String(), err
}

// writeDirectory writes an installation directory with one Secret per entry of secrets.
func writeDirectory(t *testing.T, values string, secrets map[string]string) string {
	t.Helper()
	path := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(path, "secrets"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(path, "loco-control-plane.yaml"), []byte(values), 0600))
	for name, value := range secrets {
		require.NoError(t, os.WriteFile(filepath.Join(path, "secrets", name+".yaml"),
			[]byte(install.SecretManifest(name, value)), 0600))
	}
	return path
}

func TestUpgradeRefusalsChangeNothing(t *testing.T) {
	const (
		kept       = "original"
		replaced   = "replacement"
		values     = "api: {replicaCount: 3}\n"
		clickHouse = "loco-clickhouse-ingest"
		seal       = "openbao-seal"
		apiEnv     = "loco-api-env"
	)
	installed := map[string]string{clickHouse: kept, seal: kept, apiEnv: kept}
	older, first, next := install.Publish(t, "0.9.0"), install.Publish(t, "1.0.0"), install.Publish(t, "1.0.1")
	fixture := install.NewInstalled(t, writeDirectory(t, values, installed), first, clickHouse)

	for name, test := range map[string]struct {
		release install.Release
		secrets map[string]string
		want    string
	}{
		"seal key": {
			next, map[string]string{clickHouse: kept, seal: replaced, apiEnv: replaced},
			"loco-system/openbao-seal holds another seal key",
		},
		"ClickHouse password": {
			next, map[string]string{clickHouse: replaced, seal: kept, apiEnv: replaced},
			"cannot change loco-system/loco-clickhouse-ingest: the passwords of Loco's own ClickHouse stay as installed",
		},
		"downgrade": {
			older, map[string]string{clickHouse: kept, seal: kept, apiEnv: replaced},
			"helm rollback loco-control-plane --namespace loco-system",
		},
	} {
		t.Run(name, func(t *testing.T) {
			before := fixture.Versions(t)
			_, err := upgradeCommand(t, test.release, writeDirectory(t, "api: {replicaCount: 4}\n", test.secrets))
			require.ErrorContains(t, err, test.want)
			require.Equal(t, before, fixture.Versions(t))
		})
	}
}

func TestUpgradeAppliesSettingsAndSecretsAtTheSameVersion(t *testing.T) {
	release := install.Publish(t, "1.0.0")
	fixture := install.NewInstalled(
		t,
		writeDirectory(t, "{}", map[string]string{"loco-api-env": "original"}),
		release,
		"",
	)

	out, err := upgradeCommand(t, release,
		writeDirectory(t, "api: {replicaCount: 4}\n", map[string]string{"loco-api-env": "replacement"}))
	require.NoError(t, err)
	require.Contains(t, out, "Updating Secrets: loco-system/loco-api-env\n")
	require.NotContains(t, out, "replacement")
	require.Contains(t, fixture.Values(t), "replicas=4")

	before := fixture.Versions(t)
	_, err = upgradeCommand(t, release)
	require.NoError(t, err)
	require.Equal(t, before, fixture.Versions(t))
}
