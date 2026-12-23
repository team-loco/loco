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
	options := testOptions(t, "DATABASE_URL=postgres://fixture\n")
	options.Flux, options.Bundle = false, ""
	return options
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
			options.Postgres, options.Registry = true, testRegistry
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
				if strings.Contains(string(data), "example.com") {
					t.Errorf("%s keeps an example hostname", path)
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
			secrets := filepath.Join(options.Output, test.control, "secrets")
			if key := readSecret(t, filepath.Join(secrets, "openbao-seal.yaml"))["key"]; key == "" {
				t.Error("no seal key")
			}
			env := readSecret(t, filepath.Join(secrets, "api-env.yaml"))
			if env["DATABASE_URL"] != "postgres://fixture" {
				t.Error("API environment differs from input")
			}

			var control struct {
				ControlPlaneHostname string `json:"controlPlaneHostname"`
				API                  struct {
					ExistingSecret string `json:"existingSecret"`
					Registry       struct {
						Auth    string `json:"auth"`
						Service string `json:"service"`
					} `json:"registry"`
				} `json:"api"`
				ObsProxy struct {
					Ingest struct {
						Hostname string `json:"hostname"`
					} `json:"ingest"`
				} `json:"obsProxy"`
				Postgres struct {
					Enabled bool `json:"enabled"`
				} `json:"postgres"`
				Registry struct {
					Enabled bool `json:"enabled"`
				} `json:"registry"`
			}
			readValues(t, filepath.Join(options.Output, test.control, "loco-control-plane.yaml"), &control)
			if control.ControlPlaneHostname != "api.test" || control.API.ExistingSecret != "loco-api-env" ||
				control.API.Registry.Auth != "token" || control.API.Registry.Service != options.Registry {
				t.Errorf("control-plane values lack a base or cluster setting: %+v", control)
			}
			if !control.Postgres.Enabled || !control.Registry.Enabled {
				t.Errorf("control-plane values do not run PostgreSQL and the registry: %+v", control)
			}
			if control.ObsProxy.Ingest.Hostname != testIngest {
				t.Errorf("obsProxy.ingest.hostname is %q, want %q", control.ObsProxy.Ingest.Hostname, testIngest)
			}
			var worker struct {
				Global struct {
					Region   string `json:"region"`
					Exporter struct {
						Endpoint    string `json:"endpoint"`
						IngestToken struct {
							Enabled bool `json:"enabled"`
						} `json:"ingestToken"`
					} `json:"exporter"`
				} `json:"global"`
			}
			readValues(t, filepath.Join(options.Output, test.worker, "loco-worker.yaml"), &worker)
			if worker.Global.Region != options.Region || !worker.Global.Exporter.IngestToken.Enabled {
				t.Errorf("worker values lack a base or cluster setting: %+v", worker)
			}
			if endpoint := worker.Global.Exporter.Endpoint; endpoint != "https://"+testIngest {
				t.Errorf("global.exporter.endpoint is %q, want https://%s", endpoint, testIngest)
			}
		})
	}
}

func TestInstallationReadmeNamesTheSettingsLeftToTheOperator(t *testing.T) {
	t.Parallel()
	for _, registry := range []string{"", testRegistry} {
		options := installationOptions(t)
		options.Registry = registry
		if err := Init(options); err != nil {
			t.Fatal(err)
		}
		readme, err := os.ReadFile(filepath.Join(options.Output, "README.md"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(readme), SolversURL) {
			t.Errorf("registry %q: README does not link the certificate solver example:\n%s", registry, readme)
		}
		if named := strings.Contains(string(readme), "api.registry.service"); named != (registry == "") {
			t.Errorf("registry %q: README names api.registry.service: %v", registry, named)
		}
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
