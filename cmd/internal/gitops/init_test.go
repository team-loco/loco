package gitops

import (
	"bytes"
	"encoding/base64"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

const (
	controlPlaneCluster = "control-plane"
	workerCluster       = "worker"
)

// testOptions returns init options for a GitOps repository in a fresh output.
func testOptions(t *testing.T) InitOptions {
	t.Helper()
	return InitOptions{
		Output: filepath.Join(t.TempDir(), "fleet"),
		Flux:   true,
		Bundle: "oci://registry.test/platform@sha256:" + strings.Repeat("a", 64),
	}
}

func TestInitWritesFreshSecretsAndBothReconciliationLayers(t *testing.T) {
	t.Parallel()
	options := testOptions(t)
	if err := Init(options); err != nil {
		t.Fatal(err)
	}
	seal := readSecret(t, filepath.Join(options.Output, "clusters", controlPlaneCluster, "config", "openbao-seal.yaml"))
	checkSealKey(t, seal["key"])
	readme, err := os.ReadFile(filepath.Join(options.Output, "README.md"))
	if err != nil || !strings.Contains(string(readme), "encrypt them before committing") {
		t.Fatalf("missing encryption guidance: %v", err)
	}
	for _, role := range []string{controlPlaneCluster, workerCluster} {
		data, readErr := os.ReadFile(filepath.Join(options.Output, "bases", role, "loco.yaml"))
		if readErr != nil {
			t.Fatal(readErr)
		}
		if strings.Count(string(data), "\nkind: Kustomization") != 2 {
			t.Fatal("scaffold omitted a reconciliation layer")
		}
	}
	for cohort, ref := range map[string]string{
		"control-plane":      `"digest": "sha256:` + strings.Repeat("a", 64),
		"workers-production": `"digest": "sha256:` + strings.Repeat("a", 64),
		"workers-staging":    `"semver"`,
	} {
		data, readErr := os.ReadFile(filepath.Join(options.Output, "releases", cohort+".yaml"))
		if readErr != nil {
			t.Fatal(readErr)
		}
		if !strings.Contains(string(data), ref) || !strings.Contains(string(data), "oci://registry.test/platform") {
			t.Errorf("%s does not select %s of the bundle:\n%s", cohort, ref, data)
		}
	}
}

func TestInitSingleCluster(t *testing.T) {
	t.Parallel()
	options := testOptions(t)
	options.SingleCluster, options.Name = true, "combined"
	if err := Init(options); err != nil {
		t.Fatal(err)
	}
	clusters, err := os.ReadDir(filepath.Join(options.Output, "clusters"))
	if err != nil || len(clusters) != 1 || clusters[0].Name() != "combined" {
		t.Fatalf("clusters: %v, %v", clusters, err)
	}
	for _, release := range []string{"loco-control-plane", "loco-worker"} {
		if _, err = os.Stat(
			filepath.Join(options.Output, "clusters", "combined", "values", release+".yaml"),
		); err != nil {
			t.Fatal(err)
		}
	}
	readSecret(t, filepath.Join(options.Output, "clusters", "combined", "config", "openbao-seal.yaml"))
	base, err := os.ReadFile(filepath.Join(options.Output, "bases", "all", "loco.yaml"))
	if err != nil || !strings.Contains(string(base), "path: ./all") {
		t.Fatalf("combined entry: %s, %v", base, err)
	}
	var example, worker map[string]any
	readValues(t, filepath.Join("..", "..", "..", "examples", "gitops", workerDir+workerValues), &example)
	readValues(t, filepath.Join(options.Output, "clusters", "combined", workerValues), &worker)
	want, got := slices.Sorted(maps.Keys(example)), slices.Sorted(maps.Keys(worker))
	if !slices.Equal(got, want) {
		t.Errorf("worker settings: %v, want %v", got, want)
	}
	cluster, err := os.ReadFile(filepath.Join(options.Output, "clusters", "combined", "kustomization.yaml"))
	if err != nil || !strings.Contains(string(cluster), "./clusters/combined/config") {
		t.Fatalf("config path: %s, %v", cluster, err)
	}
}

func TestInitRejectsAnUnsafeClusterName(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"", "../outside", "West", "west-", strings.Repeat("a", 64)} {
		options := testOptions(t)
		options.SingleCluster, options.Name = true, name
		if err := Init(options); err == nil || !strings.Contains(err.Error(), "--name") {
			t.Errorf("name %q: error %v, want one about --name", name, err)
		}
	}
}

func checkSealKey(t *testing.T, encoded string) {
	t.Helper()
	key, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if len(key) != 32 {
		t.Errorf("seal key holds %d bytes, want 32", len(key))
	}
	if bytes.Equal(key, make([]byte, len(key))) {
		t.Error("seal key is the example's zero key")
	}
}

func readSecret(t *testing.T, path string) map[string]string {
	t.Helper()
	var secret struct {
		StringData map[string]string `json:"stringData"`
	}
	readValues(t, path, &secret)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("secret mode: %v", info.Mode())
	}
	return secret.StringData
}

func readValues(t *testing.T, path string, into any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = yaml.Unmarshal(data, into); err != nil {
		t.Fatal(err)
	}
}
