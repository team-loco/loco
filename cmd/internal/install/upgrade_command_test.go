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
		kept       = "key: original"
		replaced   = "key: replacement"
		values     = "api: {replicaCount: 3}\n"
		clickHouse = "loco-clickhouse-ingest"
		seal       = "openbao-seal"
		apiEnv     = "loco-api-env"
	)
	installed := map[string]string{clickHouse: kept, seal: kept, apiEnv: kept}
	older, first := install.Publish(t, "0.9.0"), install.Publish(t, "1.0.0")
	next, minor := install.Publish(t, "1.0.1"), install.Publish(t, "1.1.0")
	t.Setenv("HOME", t.TempDir())
	fixture := install.NewInstalled(t, writeDirectory(t, values, installed), first, clickHouse)

	for name, test := range map[string]struct {
		release install.Release
		secrets map[string]string
		// hostname is the control plane's in the directory.
		hostname string
		want     string
	}{
		"seal key": {
			next, map[string]string{clickHouse: kept, seal: replaced, apiEnv: replaced}, "",
			"loco-system/openbao-seal holds another seal key",
		},
		"ClickHouse password": {
			next, map[string]string{clickHouse: replaced, seal: kept, apiEnv: replaced}, "",
			"cannot change loco-system/loco-clickhouse-ingest: the passwords of Loco's own ClickHouse stay as installed",
		},
		"downgrade": {
			older, map[string]string{clickHouse: kept, seal: kept, apiEnv: replaced}, "",
			"cannot downgrade loco-control-plane from 1.0.0 to 0.9.0",
		},
		"new minor without a session for the directory's hostname": {
			minor, installed, "api.new.test",
			"no session for api.new.test; run\nlocoadm login --api https://api.new.test --web https://app.new.test\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			before := fixture.Versions(t)
			settings := "api: {replicaCount: 4, env: {WEB_URL: 'https://app.new.test'}}\n" +
				"controlPlaneHostname: '" + test.hostname + "'\n"
			_, err := upgradeCommand(t, test.release, writeDirectory(t, settings, test.secrets))
			require.ErrorContains(t, err, test.want)
			require.NotContains(t, err.Error(), "helm rollback")
			require.Equal(t, before, fixture.Versions(t))
		})
	}
}

func TestUpgradeAppliesSettingsAndSecretsAtTheSameVersion(t *testing.T) {
	release := install.Publish(t, "1.0.0")
	fixture := install.NewInstalled(
		t,
		writeDirectory(t, "{}", map[string]string{"loco-api-env": "key: original"}),
		release,
		"",
	)

	out, err := upgradeCommand(t, release,
		writeDirectory(t, "api: {replicaCount: 4}\n", map[string]string{"loco-api-env": "key: replacement"}))
	require.NoError(t, err)
	require.Contains(t, out, "Updating Secrets: loco-system/loco-api-env\n")
	require.NotContains(t, out, "replacement")
	require.Contains(t, fixture.Values(t), "replicas=4")

	before := fixture.Versions(t)
	_, err = upgradeCommand(t, release)
	require.NoError(t, err)
	require.Equal(t, before, fixture.Versions(t))
}

func TestUpgradeRollsOutOnlyThePodsThatReadAChangedSecret(t *testing.T) {
	const (
		reader, bystander = "loco-api-env", "bystander"
		optional, unread  = "optional", "unread"
	)
	release := install.Publish(t, "1.0.0", reader, bystander, optional)
	directory := func(values map[string]string) string { return writeDirectory(t, "{}", values) }
	secrets := func(readerData string) map[string]string {
		return map[string]string{reader: readerData, bystander: "key: same", unread: "key: same"}
	}
	fixture := install.NewInstalled(t, directory(secrets("key: original, extra: original")), release, "")
	// upgraded runs the command and requires the Pods of exactly the named StatefulSets to roll out.
	upgraded := func(t *testing.T, want []string, args ...string) {
		t.Helper()
		before, revision := fixture.Rollouts(t)
		_, err := upgradeCommand(t, release, args...)
		require.NoError(t, err)
		after, next := fixture.Rollouts(t)
		var got []string
		for name := range after {
			if after[name] != before[name] {
				got = append(got, name)
			}
		}
		require.ElementsMatch(t, want, got)
		if len(want) == 0 {
			require.Equal(t, revision, next)
		} else {
			require.Equal(t, revision+1, next)
		}
	}

	upgraded(t, nil)
	upgraded(t, []string{reader}, directory(secrets("key: replacement, extra: original")))
	removed := directory(secrets("key: replacement"))
	upgraded(t, []string{reader}, removed)
	upgraded(t, nil, removed)
	upgraded(t, nil)

	other := secrets("key: replacement")
	other[unread] = "key: replacement"
	upgraded(t, nil, directory(other))

	other[optional] = "key: added"
	upgraded(t, []string{optional}, directory(other))

	other[reader] = "key: written before a kill"
	killed := directory(other)
	fixture.ApplySecrets(t, killed)
	upgraded(t, []string{reader}, killed)
	fixture.ApplySecrets(t, directory(secrets("key: written before another kill")))
	upgraded(t, []string{reader})

	_, revision := fixture.Rollouts(t)
	fixture.Rollback(t, revision-1)
	upgraded(t, []string{reader})
	upgraded(t, nil)
}

func TestDowngradeNamesTheRevisionOfTheOlderVersion(t *testing.T) {
	older, first, next := install.Publish(t, "0.9.0"), install.Publish(t, "1.0.0"), install.Publish(t, "1.0.1")
	install.NewInstalled(t, writeDirectory(t, "{}", nil), first, "")
	for _, settings := range []string{"api: {replicaCount: 3}", "api: {replicaCount: 4}"} {
		_, err := upgradeCommand(t, next, writeDirectory(t, settings, nil))
		require.NoError(t, err)
	}
	_, err := upgradeCommand(t, older)
	require.ErrorContains(t, err, "cannot downgrade loco-control-plane from 1.0.1 to 0.9.0")
	require.ErrorContains(t, err,
		"helm rollback loco-control-plane 1 --namespace loco-system --kube-context "+install.TestContext)
}

func TestUpgradeNamesTheCommandsThatFinishAnInstallation(t *testing.T) {
	release := install.Publish(t, "1.0.0")
	install.NewInstalled(t, writeDirectory(t, "{}", nil), release, "")
	path := writeDirectory(t, "{}", nil)
	require.NoError(t, os.WriteFile(filepath.Join(path, "loco-worker.yaml"), []byte("{}"), 0600))
	_, err := upgradeCommand(t, release, path)
	require.ErrorContains(t, err, "loco-worker, which is not installed; run locoadm upgrade without "+path+
		", then locoadm install "+path+" to add it")
}

func TestUpgradeReusesThePrerequisitesSettings(t *testing.T) {
	first, next := install.Publish(t, "1.0.0"), install.Publish(t, "1.0.1")
	path := writeDirectory(t, "{}", nil)
	// The cert-manager chart refuses settings it does not know.
	require.NoError(t, os.WriteFile(filepath.Join(path, "cert-manager.yaml"), []byte("replicaCount: 2"), 0600))
	fixture := install.NewInstalled(t, path, first, "")

	out, err := upgradeCommand(t, next)
	require.NoError(t, err)
	require.Contains(t, out, "Loco 1.0.1 is installed")
	version, values := fixture.CertManager(t)
	require.Equal(t, "1.0.1", version)
	require.Equal(t, map[string]any{"replicaCount": 2.0}, values)
}
