package gitops

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// installationOptions returns init options for an installation without Flux.
func installationOptions(t *testing.T) InitOptions {
	t.Helper()
	return InitOptions{Output: filepath.Join(t.TempDir(), "loco")}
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
		{"two clusters", false, controlPlaneCluster, workerCluster, []string{
			controlPlaneCluster, controlPlaneCluster + "/secrets", workerCluster, workerCluster + "/secrets",
		}},
		{"single cluster", true, single, single, []string{
			single, single + "/secrets",
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			options := installationOptions(t)
			options.SingleCluster, options.Name = test.single, single
			if err := Init(options); err != nil {
				t.Fatal(err)
			}

			output := os.DirFS(options.Output)
			var directories []string
			if err := fs.WalkDir(output, ".", func(path string, entry fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if entry.IsDir() {
					directories = append(directories, path)
					return nil
				}
				data, err := fs.ReadFile(output, path)
				if strings.Contains(strings.ToLower(string(data)), "flux") {
					t.Errorf("%s mentions Flux", path)
				}
				if strings.Contains(string(data), "example-") {
					t.Errorf("%s keeps an example credential", path)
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
			}
			readValues(t, filepath.Join(options.Output, test.worker, "loco-worker.yaml"), &worker)
			create := worker.CertManager.Issuer.Create
			if shared := create != nil && !*create; shared != test.single {
				t.Errorf("worker uses the control plane's certificate issuer: %v, want %v", shared, test.single)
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

func TestInitBundleBelongsToFlux(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		flux   bool
		bundle string
	}{
		{"bundle without flux", false, "oci://registry.test/platform@sha256:" + strings.Repeat("a", 64)},
		{"flux without bundle", true, ""},
		{"flux with an unpinned bundle", true, "oci://registry.test/platform:latest"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			options := installationOptions(t)
			options.Flux, options.Bundle = test.flux, test.bundle
			if err := Init(options); err == nil || !strings.Contains(err.Error(), "--bundle") {
				t.Errorf("error %v, want one about --bundle", err)
			}
			if _, err := os.Stat(options.Output); !os.IsNotExist(err) {
				t.Errorf("rejected options left %s behind: %v", options.Output, err)
			}
		})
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
