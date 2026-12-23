package install

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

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
