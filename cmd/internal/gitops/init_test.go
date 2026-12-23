package gitops

import (
	"encoding/base64"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

func readSecret(t *testing.T, path string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var secret struct {
		StringData map[string]string `json:"stringData"`
	}
	if err = yaml.Unmarshal(data, &secret); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("secret mode: %v", info.Mode())
	}
	return secret.StringData
}

const (
	controlPlaneCluster = "control-plane"
	workerCluster       = "worker"
	testAdmin           = "admin@test.local"
	testDomain          = "apps.test"
	testRegistry        = "images.test"
	testIngest          = "ingest.test"
)

// testOptions writes env as the API environment file and returns init options for a fresh output.
func testOptions(t *testing.T, env string) InitOptions {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "api.env")
	if err := os.WriteFile(path, []byte(env), 0600); err != nil {
		t.Fatal(err)
	}
	return InitOptions{
		Output:     filepath.Join(root, "fleet"),
		API:        "https://api.test",
		Web:        "https://web.test",
		Domain:     testDomain,
		Ingest:     testIngest,
		Region:     "test-east",
		Admin:      testAdmin,
		Flux:       true,
		Bundle:     "oci://registry.test/platform@sha256:" + strings.Repeat("a", 64),
		APIEnvFile: path,
	}
}

func TestInitWritesFreshSecretsAndBothReconciliationLayers(t *testing.T) {
	t.Parallel()
	options := testOptions(t, "DATABASE_URL=postgres://fixture\nAUTH_ISSUERS=[]\n")
	if err := Init(options); err != nil {
		t.Fatal(err)
	}
	sealFile := filepath.Join(options.Output, "clusters", controlPlaneCluster, "config", "openbao-seal.yaml")
	seal := readSecret(t, sealFile)
	key, err := base64.StdEncoding.DecodeString(seal["key"])
	if err != nil || len(key) != 32 {
		t.Fatalf("invalid seal key length: %d, %v", len(key), err)
	}
	api := readSecret(t, filepath.Join(options.Output, "clusters", controlPlaneCluster, "config", "api-env.yaml"))
	if api["DATABASE_URL"] != "postgres://fixture" {
		t.Fatal("API environment differs from input")
	}
	readme, err := os.ReadFile(filepath.Join(options.Output, "README.md"))
	if err != nil || !strings.Contains(string(readme), "encrypt them before committing") {
		t.Fatalf("missing encryption guidance: %v", err)
	}
	for _, role := range []string{controlPlaneCluster, workerCluster} {
		data, readErr := os.ReadFile(
			filepath.Join(
				options.Output,
				"bases",
				role,
				"loco.yaml",
			),
		)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if strings.Count(string(data), "kind: Kustomization") != 2 {
			t.Fatal("scaffold omitted a reconciliation layer")
		}
	}
	for _, values := range []string{
		filepath.Join("control-plane", "values", "loco-control-plane.yaml"),
		filepath.Join("worker-staging", "values", "loco-worker.yaml"),
	} {
		data, readErr := os.ReadFile(filepath.Join(options.Output, "clusters", values))
		if readErr != nil {
			t.Fatal(readErr)
		}
		var parsed struct {
			CertManager struct {
				Issuer struct {
					Solvers *[]any `json:"solvers"`
				} `json:"issuer"`
			} `json:"certManager"`
		}
		if readErr = yaml.Unmarshal(data, &parsed); readErr != nil {
			t.Fatal(readErr)
		}
		if solvers := parsed.CertManager.Issuer.Solvers; solvers == nil || len(*solvers) != 0 {
			t.Fatalf("%s scaffolds ACME solvers %v, want an empty list the operator fills", values, solvers)
		}
	}
	cohort, err := os.ReadFile(filepath.Join(options.Output, "releases", "workers-staging.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cohort), "semver:") {
		t.Fatal("staging lost automatic stable release selection")
	}
}

func TestInitSingleCluster(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	env := filepath.Join(root, "api.env")
	if err := os.WriteFile(env, []byte("DATABASE_URL=postgres://fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	options := InitOptions{
		Output:        filepath.Join(root, "fleet"),
		API:           "http://api.test:8000",
		Web:           "http://web.test:5173",
		Domain:        testDomain,
		Ingest:        testIngest,
		Region:        "local",
		Admin:         testAdmin,
		Flux:          true,
		Bundle:        "oci://registry.test/platform@sha256:" + strings.Repeat("a", 64),
		APIEnvFile:    env,
		SingleCluster: true,
		Name:          "combined",
	}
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
	cluster, err := os.ReadFile(filepath.Join(options.Output, "clusters", "combined", "kustomization.yaml"))
	if err != nil || !strings.Contains(string(cluster), "./clusters/combined/config") {
		t.Fatalf("config path: %s, %v", cluster, err)
	}
	options.Output = filepath.Join(root, "invalid")
	options.Name = "../outside"
	if err = Init(options); err == nil {
		t.Fatal("accepted an unsafe cluster name")
	}
}

func TestInitPostgresWaitsForTheOperator(t *testing.T) {
	t.Parallel()
	for _, single := range []bool{false, true} {
		options := testOptions(t, "AUTH_ISSUERS=[]\n")
		options.SingleCluster, options.Name, options.Postgres = single, "local", true
		if err := Init(options); err != nil {
			t.Fatal(err)
		}
		base := "control-plane"
		if single {
			base = "all"
		}
		data, err := os.ReadFile(filepath.Join(options.Output, "bases", base, "loco.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		paths := map[string]string{}
		var config []string
		for document := range strings.SplitSeq(string(data), "\n---\n") {
			var kustomization struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
				Spec struct {
					Path      string `json:"path"`
					DependsOn []struct {
						Name string `json:"name"`
					} `json:"dependsOn"`
				} `json:"spec"`
			}
			if err = yaml.Unmarshal([]byte(document), &kustomization); err != nil {
				t.Fatal(err)
			}
			paths[kustomization.Metadata.Name] = kustomization.Spec.Path
			if kustomization.Metadata.Name == "loco-cluster-config" {
				for _, dependency := range kustomization.Spec.DependsOn {
					config = append(config, dependency.Name)
				}
			}
		}
		if paths["loco-postgres"] != "./postgres-operator" {
			t.Errorf("single=%v: base applies %v, want loco-postgres at ./postgres-operator", single, paths)
		}
		if strings.Join(config, " ") != "loco-namespaces loco-postgres-operator" {
			t.Errorf("single=%v: loco-cluster-config depends on %v", single, config)
		}
		values, err := os.ReadFile(filepath.Join(options.Output, "bases", "control-plane", "values", "values.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		var parsed struct {
			Postgres struct {
				Enabled bool `json:"enabled"`
			} `json:"postgres"`
		}
		if err = yaml.Unmarshal(values, &parsed); err != nil || !parsed.Postgres.Enabled {
			t.Errorf("single=%v: control-plane values do not enable postgres: %v", single, err)
		}
	}
}

func TestInitRegistryPointsTheControlPlaneAtTheBundledRegistry(t *testing.T) {
	t.Parallel()
	options := testOptions(t, "AUTH_ISSUERS=[]\n")
	options.Registry = testRegistry
	if err := Init(options); err != nil {
		t.Fatal(err)
	}
	var control struct {
		Registry struct {
			Enabled  bool   `json:"enabled"`
			Hostname string `json:"hostname"`
		} `json:"registry"`
		API struct {
			Registry struct {
				Service string `json:"service"`
			} `json:"registry"`
		} `json:"api"`
	}
	readValues(t, filepath.Join(options.Output, "clusters", controlPlaneCluster, "values", "loco-control-plane.yaml"),
		&control)
	if !control.Registry.Enabled {
		t.Error("control-plane values do not enable the registry")
	}
	if control.Registry.Hostname != options.Registry {
		t.Errorf("registry.hostname is %q, want %q", control.Registry.Hostname, options.Registry)
	}
	if control.API.Registry.Service != options.Registry {
		t.Errorf("api.registry.service is %q, want %q", control.API.Registry.Service, options.Registry)
	}
}

func TestInitPointsBothReleasesAtTheIngestHostname(t *testing.T) {
	t.Parallel()
	options := testOptions(t, "AUTH_ISSUERS=[]\n")
	if err := Init(options); err != nil {
		t.Fatal(err)
	}
	var control struct {
		ObsProxy struct {
			Ingest struct {
				Hostname string `json:"hostname"`
			} `json:"ingest"`
		} `json:"obsProxy"`
	}
	readValues(t, filepath.Join(options.Output, "clusters", controlPlaneCluster, "values", "loco-control-plane.yaml"),
		&control)
	if control.ObsProxy.Ingest.Hostname != testIngest {
		t.Errorf("obsProxy.ingest.hostname is %q, want %q", control.ObsProxy.Ingest.Hostname, testIngest)
	}
	var worker struct {
		Global struct {
			Exporter struct {
				Endpoint string `json:"endpoint"`
			} `json:"exporter"`
		} `json:"global"`
	}
	readValues(t, filepath.Join(options.Output, "clusters", "worker-staging", "values", "loco-worker.yaml"), &worker)
	if want := "https://" + testIngest; worker.Global.Exporter.Endpoint != want {
		t.Errorf("global.exporter.endpoint is %q, want %q", worker.Global.Exporter.Endpoint, want)
	}
}

func TestInitRejectsAnythingButAHostname(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		flag  string
		value string
		set   func(options *InitOptions, value string)
	}{
		{"--ingest", "", func(options *InitOptions, value string) { options.Ingest = value }},
		{"--ingest", "https://ingest.test", func(options *InitOptions, value string) { options.Ingest = value }},
		{"--domain", "*.apps.test", func(options *InitOptions, value string) { options.Domain = value }},
		{"--registry", "https://images.test", func(options *InitOptions, value string) { options.Registry = value }},
	} {
		options := testOptions(t, "AUTH_ISSUERS=[]\n")
		test.set(&options, test.value)
		if err := Init(options); err == nil || !strings.Contains(err.Error(), test.flag) {
			t.Errorf("%s %q: error %v, want one naming the flag", test.flag, test.value, err)
		}
	}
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

func TestInitWritesNoNullDocuments(t *testing.T) {
	t.Parallel()
	for _, flux := range []bool{false, true} {
		for _, single := range []bool{false, true} {
			options := testOptions(t, "AUTH_ISSUERS=[]\n")
			options.SingleCluster, options.Name = single, controlPlaneCluster
			options.Postgres, options.Registry = true, testRegistry
			if !flux {
				options.Flux, options.Bundle = false, ""
			}
			if err := Init(options); err != nil {
				t.Fatal(err)
			}
			output := os.DirFS(options.Output)
			if err := fs.WalkDir(output, ".", func(path string, entry fs.DirEntry, err error) error {
				if err != nil || entry.IsDir() {
					return err
				}
				data, err := fs.ReadFile(output, path)
				for document := range strings.SplitSeq(string(data), "---\n") {
					if strings.TrimSpace(document) == "null" {
						t.Errorf("flux=%v single=%v: %s holds a null document", flux, single, path)
					}
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
}
