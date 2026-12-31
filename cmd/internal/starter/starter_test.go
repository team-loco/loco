package starter

import (
	"bytes"
	"encoding/base64"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// testOptions returns options for a fresh output directory.
func testOptions(t *testing.T) Options {
	t.Helper()
	return Options{Output: filepath.Join(t.TempDir(), "loco")}
}

func TestInitWritesInstallationDirectories(t *testing.T) {
	t.Parallel()
	const single = "worker-staging"
	for _, test := range []struct {
		name            string
		single          bool
		control, worker string
		directories     []string
	}{
		{"two clusters", false, controlPlaneDirectory, workerDirectory, []string{
			controlPlaneDirectory, controlPlaneDirectory + "/secrets", workerDirectory, workerDirectory + "/secrets",
		}},
		{"single cluster", true, single, single, []string{
			single, single + "/secrets",
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			options := testOptions(t)
			options.SingleCluster, options.Name = test.single, single
			if err := Init(options); err != nil {
				t.Fatal(err)
			}

			output := os.DirFS(options.Output)
			var directories []string
			if err := fs.WalkDir(output, ".", func(path string, entry fs.DirEntry, err error) error {
				if err == nil && entry.IsDir() {
					directories = append(directories, path)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if want := append([]string{"."}, test.directories...); !slices.Equal(directories, want) {
				t.Errorf("directories %v, want %v", directories, want)
			}

			manifests, err := fs.Glob(output, "*/secrets/*")
			if err != nil {
				t.Fatal(err)
			}
			want := []string{
				test.control + "/secrets/api-env.yaml",
				test.control + "/secrets/clickhouse-credentials.yaml",
				test.control + "/secrets/collector-namespaces.yaml",
				test.control + "/secrets/openbao-seal.yaml",
				test.control + "/secrets/system-ingest-token.yaml",
			}
			if !slices.Equal(manifests, want) {
				t.Errorf("manifests %v, want %v", manifests, want)
			}
			seal := readSecret(t, filepath.Join(options.Output, test.control, "secrets", "openbao-seal.yaml"))
			checkSealKey(t, seal["key"])

			var worker struct {
				CertManager struct {
					Issuer struct {
						Create *bool `json:"create"`
					} `json:"issuer"`
				} `json:"certManager"`
				Agent struct {
					ControlPlaneAddress string `json:"controlPlaneAddress"`
				} `json:"agent"`
			}
			readValues(t, filepath.Join(options.Output, test.worker, workerValues), &worker)
			create := worker.CertManager.Issuer.Create
			if shared := create != nil && !*create; shared != test.single {
				t.Errorf("worker uses the control plane's certificate issuer: %v, want %v", shared, test.single)
			}
			if address := worker.Agent.ControlPlaneAddress; (address != "") != test.single {
				t.Errorf("the agent's control plane address is %q", address)
			}
			readme, err := fs.ReadFile(output, "README.md")
			if err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{SolversURL, "locoadm install ./" + test.control + " "} {
				if !strings.Contains(string(readme), text) {
					t.Errorf("README lacks %q:\n%s", text, readme)
				}
			}
		})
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

func TestWriteRemovesAPartialDirectory(t *testing.T) {
	t.Parallel()
	output := filepath.Join(t.TempDir(), "installation")
	conflicting := map[string][]byte{"secrets": nil, "secrets/api-env.yaml": nil}
	if err := write(output, conflicting); err == nil {
		t.Fatal("wrote a file and a directory at one path")
	}
	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatalf("failed write left %s behind: %v", output, err)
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
