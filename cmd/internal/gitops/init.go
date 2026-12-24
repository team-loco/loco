package gitops

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	yamlv3 "go.yaml.in/yaml/v3"

	"github.com/team-loco/loco/cmd/internal/dotenv"
	"github.com/team-loco/loco/cmd/internal/host"
	example "github.com/team-loco/loco/examples/gitops"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/yaml"
)

type InitOptions struct {
	Output, API, Web, Domain, Region, Admin, APIEnvFile string
	// Ingest is the hostname the control plane receives worker telemetry on.
	Ingest string
	// Flux writes a GitOps repository for Flux, which pins Bundle, in place of files for locoadm install.
	Flux          bool
	Bundle        string
	SingleCluster bool
	// Postgres runs the API database on a CloudNativePG cluster the installation runs.
	Postgres bool
	// Registry, when set, is the hostname of a registry the control-plane chart runs.
	Registry string
	Name     string
	// Homelab sizes the installation for a small cluster.
	Homelab bool
}

//go:embed homelab
var homelabFiles embed.FS

const (
	controlPlaneDir = "clusters/control-plane"
	workerDir       = "clusters/worker-staging"
)

// Init writes a new installation's settings and generated Secrets to a new directory.
func Init(options InitOptions) error {
	if options.SingleCluster &&
		(len(options.Name) > 63 || !regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`).MatchString(options.Name)) {
		return errors.New("name must be a lowercase cluster name")
	}
	apiURL, err := host.ParseURL("--api", options.API)
	if err != nil {
		return err
	}
	webURL, err := host.ParseURL("--web", options.Web)
	if err != nil {
		return err
	}
	if options.Output == "" || options.Domain == "" || options.Region == "" || options.Admin == "" {
		return errors.New("output, domain, region and admin are required")
	}
	if err = checkHostnames(options); err != nil {
		return err
	}
	repository, pin, err := parseBundle(options)
	if err != nil {
		return err
	}
	envData, err := os.ReadFile(options.APIEnvFile)
	if err != nil {
		return err
	}
	env, err := dotenv.Parse(bytes.NewReader(envData))
	if err != nil {
		return err
	}
	replacements := strings.NewReplacer(
		"https://api.example.com",
		strings.TrimRight(options.API, "/"),
		"https://app.example.com",
		strings.TrimRight(options.Web, "/"),
		"api.example.com",
		apiURL.Hostname(),
		"app.example.com",
		webURL.Hostname(),
		"apps.example.com",
		options.Domain,
		"ingest.example.com",
		options.Ingest,
		"us-ca-1",
		options.Region,
		"admin@example.com",
		options.Admin,
		"registry.example.com",
		cmp.Or(options.Registry, "registry.example.com"),
		"example-operator-password",
		randomHex(),
		"example-migrator-password",
		randomHex(),
		"example-ingest-password",
		randomHex(),
		"example-reader-password",
		randomHex(),
		"example-token",
		randomHex(),
	)
	files, err := renderExample(repository, pin, replacements)
	if err != nil {
		return err
	}

	seal := make([]byte, 32)
	_, _ = rand.Read(seal)
	for _, secret := range []struct {
		path, name string
		data       map[string]string
	}{
		{
			"config/openbao-seal.yaml", "openbao-seal",
			map[string]string{"key": base64.StdEncoding.EncodeToString(seal)},
		},
		{"config/api-env.yaml", "loco-api-env", env},
	} {
		data, marshalErr := Secret("loco-system", secret.name, secret.data)
		if marshalErr != nil {
			return marshalErr
		}
		files[path.Join(controlPlaneDir, secret.path)] = data
	}
	if options.Postgres {
		if err = bundledPostgres(files); err != nil {
			return err
		}
	}
	if options.Registry != "" {
		if err = bundledRegistry(files, options.Registry); err != nil {
			return err
		}
	}
	if options.Homelab {
		if err = homelab(files); err != nil {
			return err
		}
	}
	if options.SingleCluster {
		if err = singleCluster(files, options); err != nil {
			return err
		}
	}
	if !options.Flux {
		return writeInstallation(files, options)
	}
	return write(options.Output, files)
}

// checkHostnames fails when a hostname flag holds anything else, such as a URL.
func checkHostnames(options InitOptions) error {
	hostnames := []struct{ flag, value string }{{"--domain", options.Domain}, {"--ingest", options.Ingest}}
	if options.Registry != "" {
		hostnames = append(hostnames, struct{ flag, value string }{"--registry", options.Registry})
	}
	for _, hostname := range hostnames {
		if len(validation.IsDNS1123Subdomain(hostname.value)) > 0 {
			return fmt.Errorf(
				"set %s to a lowercase hostname without a scheme, port or path, not %q", hostname.flag, hostname.value)
		}
	}
	return nil
}

// parseBundle splits the bundle reference --flux pins into its repository and digest.
func parseBundle(options InitOptions) (string, string, error) {
	if !options.Flux {
		if options.Bundle != "" {
			return "", "", errors.New("the --bundle flag applies only with --flux")
		}
		return "", "", nil
	}
	repository, pin, ok := strings.Cut(options.Bundle, "@sha256:")
	_, err := hex.DecodeString(pin)
	if !ok || !strings.HasPrefix(repository, "oci://") || len(pin) != 64 || err != nil {
		return "", "", errors.New("the --flux flag requires --bundle, an OCI reference pinned by SHA-256 digest")
	}
	return repository, pin, nil
}

// write creates output, which must not exist, and writes files and empty directories under it by
// their slash-separated paths. It removes output when it fails.
func write(output string, files map[string][]byte, directories ...string) (err error) {
	if err = os.Mkdir(output, 0700); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(output))
		}
	}()
	for _, name := range directories {
		if err = os.MkdirAll(filepath.Join(output, filepath.FromSlash(name)), 0700); err != nil {
			return err
		}
	}
	for name, data := range files {
		target := filepath.Join(output, filepath.FromSlash(name))
		if err = os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		if err = os.WriteFile(target, data, 0600); err != nil {
			return err
		}
	}
	return nil
}

// randomHex returns 32 random bytes as 64 hex characters.
func randomHex() string {
	data := make([]byte, 32)
	_, _ = rand.Read(data)
	return hex.EncodeToString(data)
}

const fieldName = "name"

// postgresOperator applies the bundle's CloudNativePG operator entry point.
const postgresOperator = `apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata:
  name: loco-postgres
  namespace: flux-system
spec:
  interval: 5m
  sourceRef:
    kind: OCIRepository
    name: platform-bundle
  path: ./postgres-operator
  prune: true
  wait: true
  timeout: 30m
`

// bundledPostgres adds the CloudNativePG operator to the control-plane base, makes the cluster
// configuration, and so the control-plane release, wait for it, and turns on postgres.enabled.
func bundledPostgres(files map[string][]byte) error {
	const loco = "bases/control-plane/loco.yaml"
	waits := false
	documents, err := renderYAML(files[loco], func(document map[string]any) {
		metadata, ok := document["metadata"].(map[string]any)
		if !ok || metadata[fieldName] != "loco-cluster-config" {
			return
		}
		spec, isMap := document["spec"].(map[string]any)
		dependencies, isList := spec["dependsOn"].([]any)
		if isMap && isList {
			spec["dependsOn"] = append(dependencies, map[string]any{fieldName: "loco-postgres-operator"})
			waits = true
		}
	})
	if err != nil {
		return err
	}
	if !waits {
		return errors.New("loco-cluster-config has no dependsOn list")
	}
	files[loco] = append(documents, postgresOperator...)
	return edit(files, "bases/control-plane/values/values.yaml", func(values map[string]any) error {
		values["postgres"] = map[string]any{"enabled": true}
		return nil
	})
}

// edit applies update to the YAML object files holds at name.
func edit(files map[string][]byte, name string, update func(map[string]any) error) error {
	var value map[string]any
	if err := yaml.Unmarshal(files[name], &value); err != nil {
		return err
	}
	if err := update(value); err != nil {
		return err
	}
	data, err := yaml.Marshal(value)
	files[name] = data
	return err
}

func substitute(value any, replacements *strings.Replacer) any {
	switch current := value.(type) {
	case string:
		return replacements.Replace(current)
	case map[string]any:
		for key, item := range current {
			current[key] = substitute(item, replacements)
		}
	case []any:
		for i, item := range current {
			current[i] = substitute(item, replacements)
		}
	}
	return value
}

// renderYAML returns every document in data with update applied.
func renderYAML(data []byte, update func(document map[string]any)) ([]byte, error) {
	var result bytes.Buffer
	decoder := yamlv3.NewDecoder(bytes.NewReader(data))
	for {
		var document map[string]any
		err := decoder.Decode(&document)
		if errors.Is(err, io.EOF) {
			return result.Bytes(), nil
		}
		if err != nil {
			return nil, err
		}
		if document == nil {
			continue
		}
		update(document)
		if err = writeDocument(&result, document); err != nil {
			return nil, err
		}
	}
}

// clearSolvers empties certManager.issuer.solvers, which the operator chooses.
func clearSolvers(values map[string]any) error {
	certManager, ok := values["certManager"].(map[string]any)
	issuer, isMap := certManager["issuer"].(map[string]any)
	if !ok || !isMap {
		return errors.New("example values have no certManager.issuer")
	}
	issuer["solvers"] = []any{}
	return nil
}

// renderExample returns the example repository's files with the operator's settings filled in.
func renderExample(repository, pin string, replacements *strings.Replacer) (map[string][]byte, error) {
	files := map[string][]byte{}
	if err := fs.WalkDir(example.Files, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		files[name], err = example.Files.ReadFile(name)
		return err
	}); err != nil {
		return nil, err
	}
	for _, values := range []string{
		controlPlaneDir + "/values/loco-control-plane.yaml",
		workerDir + "/values/loco-worker.yaml",
	} {
		if err := edit(files, values, clearSolvers); err != nil {
			return nil, err
		}
	}
	for name, data := range files {
		if strings.HasPrefix(name, "releases/") {
			if err := edit(files, name, func(source map[string]any) error {
				spec, ok := source["spec"].(map[string]any)
				if !ok {
					return errors.New("bundle source has no spec")
				}
				spec["url"] = repository
				if path.Base(name) != "workers-staging.yaml" {
					spec["ref"] = map[string]string{"digest": "sha256:" + pin}
				}
				return nil
			}); err != nil {
				return nil, err
			}
			data = files[name]
		}
		if !strings.HasSuffix(name, ".yaml") {
			files[name] = []byte(replacements.Replace(string(data)))
			continue
		}
		rendered, err := renderYAML(data, func(document map[string]any) { substitute(document, replacements) })
		if err != nil {
			return nil, err
		}
		files[name] = rendered
	}
	return files, nil
}

// singleCluster combines the two example clusters into one that runs both releases.
func singleCluster(files map[string][]byte, options InitOptions) error {
	files["bases/all/kustomization.yaml"] = []byte(
		"apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\n" +
			"resources: [loco.yaml, ../control-plane/values, ../worker/values]\n",
	)
	files["bases/all/loco.yaml"] = bytes.ReplaceAll(
		files["bases/control-plane/loco.yaml"], []byte("./control-plane"), []byte("./all"))
	const workerValues = controlPlaneDir + "/values/loco-worker.yaml"
	files[workerValues] = files[workerDir+"/values/loco-worker.yaml"]
	if err := edit(files, workerValues, func(values map[string]any) error {
		values["certManager"] = map[string]any{"issuer": map[string]any{"create": false, "email": options.Admin}}
		return nil
	}); err != nil {
		return err
	}
	const kustomization = controlPlaneDir + "/kustomization.yaml"
	if err := edit(files, kustomization, func(cluster map[string]any) error {
		cluster["resources"] = []string{"../../releases/control-plane.yaml", "../../bases/all"}
		generators, ok := cluster["configMapGenerator"].([]any)
		if !ok {
			return errors.New("cluster has no values generators")
		}
		cluster["configMapGenerator"] = append(generators, map[string]any{
			fieldName:   "loco-worker-values",
			"namespace": "flux-system",
			"files":     []string{"values.yaml=values/loco-worker.yaml"},
		})
		return nil
	}); err != nil {
		return err
	}
	cluster := path.Join("clusters", options.Name)
	files[kustomization] = bytes.ReplaceAll(
		files[kustomization], []byte("./"+controlPlaneDir+"/config"), []byte("./"+cluster+"/config"))
	maps.DeleteFunc(files, func(name string, _ []byte) bool { return strings.HasPrefix(name, workerDir+"/") })
	for _, name := range slices.Collect(maps.Keys(files)) {
		if file, ok := strings.CutPrefix(name, controlPlaneDir+"/"); ok {
			data := files[name]
			delete(files, name)
			files[path.Join(cluster, file)] = data
		}
	}
	files["README.md"] = fmt.Appendf(nil, `# Loco single-cluster repository

This repository installs a control plane and worker on one cluster through Flux.
Bootstrap Flux against clusters/%s with Flux 2.10.0 or later.

The combined base selects the bundle's ./all entry point. releases/control-plane.yaml
pins its bundle digest. Per-release overrides live in clusters/%s/values/;
shared defaults live under bases/. Review endpoints, credentials and certificate settings.

The Secret files are plaintext: encrypt them before committing, or supply the named
Secrets through External Secrets. Keep the seal key in offline custody.
Use locoadm cluster create with --kube-context to deliver the worker join token after Flux bootstrap.

See https://docs.loco.build/reference/installation for enrollment, upgrades and recovery.
`, options.Name, options.Name)
	return nil
}

func writeDocument(output *bytes.Buffer, document any) error {
	encoded, err := yaml.Marshal(document)
	if err != nil {
		return err
	}
	output.Write(encoded)
	output.WriteString("---\n")
	return nil
}

// homelab merges the homelab sizing into each chart's values.
func homelab(files map[string][]byte) error {
	for chart, values := range map[string]string{
		"loco-control-plane": controlPlaneDir + "/values/loco-control-plane.yaml",
		"loco-worker":        workerDir + "/values/loco-worker.yaml",
	} {
		data, err := homelabFiles.ReadFile("homelab/" + chart + ".yaml")
		if err != nil {
			return err
		}
		var sizing map[string]any
		if err = yaml.Unmarshal(data, &sizing); err != nil {
			return err
		}
		if err = edit(files, values, func(current map[string]any) error {
			maps.Copy(current, loader.MergeMaps(current, sizing))
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// bundledRegistry turns on the control-plane chart's registry at hostname.
func bundledRegistry(files map[string][]byte, hostname string) error {
	return edit(files, controlPlaneDir+"/values/loco-control-plane.yaml", func(values map[string]any) error {
		values["registry"] = map[string]any{"enabled": true, "hostname": hostname}
		return nil
	})
}
