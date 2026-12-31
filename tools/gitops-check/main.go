package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/team-loco/loco/internal/platformrelease"
)

const (
	controlPlaneChart = platformrelease.ControlPlane
	workerChart       = platformrelease.Worker
	gatewayChart      = "gateway-helm"
)

// manifest holds the fields the checks read from a Kubernetes or Flux manifest.
type manifest struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name      string            `yaml:"name"`
		Namespace string            `yaml:"namespace"`
		Labels    map[string]string `yaml:"labels"`
	} `yaml:"metadata"`
	Spec struct {
		Path  string `yaml:"path"`
		Chart struct {
			Spec struct {
				Chart   string `yaml:"chart"`
				Version string `yaml:"version"`
			} `yaml:"spec"`
		} `yaml:"chart"`
		Values map[string]any `yaml:"values"`
	} `yaml:"spec"`
}

func main() {
	if err := check(context.Background(), "."); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("GitOps examples and locoadm init output pass Flux, chart values and Kubernetes schema validation")
}

func check(ctx context.Context, root string) error {
	scratch, err := os.MkdirTemp("", "loco-gitops-check-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	manifests, err := command(ctx, root, nil, "flux", "install", "--export")
	if err != nil {
		return err
	}
	if err = writeSchemas(scratch, manifests); err != nil {
		return err
	}
	version, err := command(ctx, root, nil, "kubectl", "version", "--client", "-o", "json")
	if err != nil {
		return err
	}
	var client struct {
		ClientVersion struct {
			GitVersion string `json:"gitVersion"`
		} `json:"clientVersion"`
	}
	if err = json.Unmarshal(version, &client); err != nil {
		return err
	}
	example := filepath.Join(root, "examples", "gitops")
	resources, err := buildClusters(ctx, root, example, scratch)
	if err != nil {
		return err
	}
	if err = checkPrerequisites(root, resources); err != nil {
		return err
	}
	if err = checkArgoCD(root); err != nil {
		return err
	}
	_, validationErr := command(ctx, root, resources, "kubeconform", "-strict", "-summary",
		"-kubernetes-version", strings.TrimPrefix(client.ClientVersion.GitVersion, "v"),
		"-schema-location", "default", "-schema-location",
		filepath.Join(scratch, "{{.Group}}", "{{.ResourceKind}}_{{.ResourceAPIVersion}}.json"))
	if validationErr != nil {
		return validationErr
	}
	return checkInstallations(ctx, root, scratch)
}

// buildClusters returns the Flux objects of every example cluster and what Flux builds from each, with CloudNativePG
// installed.
func buildClusters(ctx context.Context, root, example, scratch string) ([]byte, error) {
	files, err := filepath.Glob(filepath.Join(example, "clusters", "*", "*.yaml"))
	if err != nil {
		return nil, err
	}
	var resources bytes.Buffer
	for _, file := range files {
		data, readErr := os.ReadFile(file)
		if readErr != nil {
			return nil, readErr
		}
		data = bytes.Replace(data, []byte("  # components:\n  #   - "), []byte("  components:\n    - "), 1)
		entries, decodeErr := decode(data)
		if decodeErr != nil {
			return nil, fmt.Errorf("%s: %w", file, decodeErr)
		}
		if len(entries) != 1 {
			return nil, fmt.Errorf("%s holds %d objects, want one Flux Kustomization", file, len(entries))
		}
		spec := filepath.Join(scratch, "kustomization.yaml")
		//nolint:gosec // The path is inside the run's temporary directory.
		if err = os.WriteFile(spec, data, 0600); err != nil {
			return nil, err
		}
		built, buildErr := command(ctx, root, nil, "flux", "build", "kustomization", entries[0].Metadata.Name,
			"--dry-run", "--path", filepath.Join(example, entries[0].Spec.Path), "--kustomization-file", spec)
		if buildErr != nil {
			return nil, buildErr
		}
		for _, document := range [][]byte{data, built} {
			resources.Write(document)
			resources.WriteString("\n---\n")
		}
	}
	return resources.Bytes(), nil
}

func decode(data []byte) ([]manifest, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var manifests []manifest
	for {
		var object manifest
		err := decoder.Decode(&object)
		if errors.Is(err, io.EOF) {
			return manifests, nil
		}
		if err != nil {
			return nil, err
		}
		if object.Kind != "" {
			manifests = append(manifests, object)
		}
	}
}

// checkPrerequisites requires the example's third-party charts to have the versions and values a release has, and its
// loco-system namespace the labels locoadm sets.
func checkPrerequisites(root string, resources []byte) error {
	manifests, err := decode(resources)
	if err != nil {
		return err
	}
	versions, err := pinnedVersions(root)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(filepath.Join(root, "manifests", "namespaces", "loco-system.yaml"))
	if err != nil {
		return err
	}
	var system manifest
	if err = yaml.Unmarshal(data, &system); err != nil {
		return err
	}
	var found []string
	for _, object := range manifests {
		name := object.Metadata.Name
		if object.Kind == system.Kind && name == system.Metadata.Name {
			for label, want := range system.Metadata.Labels {
				if got := object.Metadata.Labels[label]; got != want {
					return fmt.Errorf("the example's Namespace %s has the label %s=%s, want %s", name, label, got, want)
				}
			}
		}
		if object.Kind != "HelmRelease" {
			continue
		}
		found = append(found, name)
		chart, ok := platformrelease.Lookup(name)
		if !ok || chart.Namespace != object.Metadata.Namespace {
			return fmt.Errorf("the example installs %s in %s, which no release does", name, object.Metadata.Namespace)
		}
		if name == controlPlaneChart || name == workerChart {
			continue
		}
		installed := object.Spec.Chart.Spec
		if want := versions[installed.Chart]; installed.Version != want {
			return fmt.Errorf("the example installs %s %s, want %s", installed.Chart, installed.Version, want)
		}
		values := chart.Values()
		if name == platformrelease.EnvoyGateway {
			// Flux installs the CRDs with the chart.
			delete(values, "crds")
		}
		if len(values)+len(object.Spec.Values) > 0 && !reflect.DeepEqual(object.Spec.Values, values) {
			return fmt.Errorf("the example sets %v on %s, want %v", object.Spec.Values, name, values)
		}
	}
	for _, chart := range platformrelease.Charts {
		if !slices.Contains(found, chart.Release) {
			return fmt.Errorf("the example has no HelmRelease %s", chart.Release)
		}
	}
	return nil
}

// checkArgoCD requires the Argo CD example's third-party charts to have the versions a release has.
func checkArgoCD(root string) error {
	versions, err := pinnedVersions(root)
	if err != nil {
		return err
	}
	for _, name := range []string{platformrelease.CertManager, platformrelease.EnvoyGateway} {
		file := filepath.Join(root, "examples", "argocd", "apps", name+".yaml")
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		var application struct {
			Spec struct {
				Source struct {
					Chart          string `yaml:"chart"`
					TargetRevision string `yaml:"targetRevision"`
				} `yaml:"source"`
			} `yaml:"spec"`
		}
		if err = yaml.Unmarshal(data, &application); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		source := application.Spec.Source
		if want := versions[source.Chart]; source.TargetRevision != want {
			return fmt.Errorf("%s installs %s %s, want %q", file, source.Chart, source.TargetRevision, want)
		}
	}
	return nil
}

// pinnedVersions returns the version a release mirrors of each third-party chart.
func pinnedVersions(root string) (map[string]string, error) {
	versions := map[string]string{}
	for _, name := range []string{platformrelease.CertManager, platformrelease.CloudNativePG} {
		data, err := os.ReadFile(filepath.Join(root, "charts", name+".yaml"))
		if err != nil {
			return nil, err
		}
		var pin struct {
			Version string `yaml:"version"`
		}
		if err = yaml.Unmarshal(data, &pin); err != nil {
			return nil, err
		}
		versions[name] = pin.Version
	}
	data, err := os.ReadFile(filepath.Join(root, "charts", workerChart, "Chart.yaml"))
	if err != nil {
		return nil, err
	}
	var worker struct {
		Dependencies []struct {
			Name    string `yaml:"name"`
			Version string `yaml:"version"`
		} `yaml:"dependencies"`
	}
	if err = yaml.Unmarshal(data, &worker); err != nil {
		return nil, err
	}
	for _, dependency := range worker.Dependencies {
		if dependency.Name == gatewayChart {
			versions[gatewayChart] = dependency.Version
		}
	}
	return versions, nil
}

// stableRender renders twice and fails when the renders differ, as they do when a template generates a value.
func stableRender(ctx context.Context, root string, args []string) ([]byte, error) {
	first, err := command(ctx, root, nil, "helm", args...)
	if err != nil {
		return nil, err
	}
	second, err := command(ctx, root, nil, "helm", args...)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(first, second) {
		return nil, fmt.Errorf("two renders of chart %s with the same values differ", args[1])
	}
	return first, nil
}

func command(ctx context.Context, dir string, input []byte, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(input)
	result, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%s: %w: %s", name, err, result)
	}
	return result, nil
}

func writeSchemas(dir string, manifest []byte) error {
	decoder := yaml.NewDecoder(bytes.NewReader(manifest))
	for {
		var crd struct {
			Kind string `yaml:"kind"`
			Spec struct {
				Group string `yaml:"group"`
				Names struct {
					Kind string `yaml:"kind"`
				} `yaml:"names"`
				Versions []struct {
					Name   string `yaml:"name"`
					Schema struct {
						OpenAPIV3Schema map[string]any `yaml:"openAPIV3Schema"`
					} `yaml:"schema"`
				} `yaml:"versions"`
			} `yaml:"spec"`
		}
		err := decoder.Decode(&crd)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if crd.Kind != "CustomResourceDefinition" {
			continue
		}
		path := filepath.Join(dir, crd.Spec.Group)
		if err := os.MkdirAll(path, 0700); err != nil {
			return err
		}
		for _, version := range crd.Spec.Versions {
			schema := version.Schema.OpenAPIV3Schema
			strictSchema(schema)
			encoded, err := json.Marshal(schema)
			if err != nil {
				return err
			}
			if err := os.WriteFile(
				filepath.Join(path, strings.ToLower(crd.Spec.Names.Kind)+"_"+version.Name+".json"),
				encoded,
				0600,
			); err != nil {
				return err
			}
		}
	}
}

func strictSchema(value any) {
	switch schema := value.(type) {
	case map[string]any:
		if _, object := schema["properties"]; object && schema["additionalProperties"] == nil &&
			schema["x-kubernetes-preserve-unknown-fields"] != true {
			schema["additionalProperties"] = false
		}
		for _, child := range schema {
			strictSchema(child)
		}
	case []any:
		for _, child := range schema {
			strictSchema(child)
		}
	}
}

func initialize(ctx context.Context, root, output string, flags ...string) error {
	args := []string{"-C", "cmd", "run", "./locoadm", "init", "--output", output}
	_, err := command(ctx, root, nil, "go", append(args, flags...)...)
	return err
}

// checkInstallations renders both charts with the values locoadm init writes, and with the services those values offer.
func checkInstallations(ctx context.Context, root, scratch string) error {
	services := []string{
		"--set", "postgres.enabled=true",
		"--set", "registry.enabled=true,registry.hostname=registry.test,api.registry.service=null",
	}
	for i, flags := range [][]string{nil, {"--single-cluster", "--name", "installation"}} {
		output := filepath.Join(scratch, fmt.Sprintf("installation-%d", i))
		if err := initialize(ctx, root, output, flags...); err != nil {
			return err
		}
		issuers := 0
		for _, chart := range []string{controlPlaneChart, workerChart} {
			values, err := filepath.Glob(filepath.Join(output, "*", chart+".yaml"))
			if err != nil {
				return err
			}
			if len(values) != 1 {
				return fmt.Errorf("locoadm init %v writes %d %s values files, want one", flags, len(values), chart)
			}
			args := chartArgs(root, chart, values[0])
			rendered, err := stableRender(ctx, root, args)
			if err != nil {
				return fmt.Errorf("locoadm init %v: %w", flags, err)
			}
			issuers += bytes.Count(rendered, []byte("\nkind: ClusterIssuer\n"))
			if chart != controlPlaneChart {
				continue
			}
			if _, err = command(ctx, root, nil, "helm", append(args, services...)...); err != nil {
				return fmt.Errorf("locoadm init %v with PostgreSQL and a registry: %w", flags, err)
			}
		}
		// Each cluster has one issuer.
		if want := 2 - i; issuers != want {
			return fmt.Errorf("locoadm init %v renders %d ClusterIssuers, want %d", flags, issuers, want)
		}
	}
	return nil
}

// solvers is the certificate setting the starter values leave empty.
const solvers = `certManager.issuer.solvers=[{"dns01":{"webhook":{"groupName":"acme.test","solverName":"check"}}}]`

// chartArgs renders a chart with a starter values file and the settings the file leaves empty.
func chartArgs(root, chart, values string) []string {
	args := []string{
		"template",
		chart,
		filepath.Join(root, "charts", chart),
		"--namespace",
		"loco-system",
		"-f",
		values,
		"--set-json",
		solvers,
	}
	region := "platformTelemetry.region"
	components := []string{"api.image.tag", "ui.image.tag", "obsProxy.image.tag"}
	if chart == workerChart {
		components = []string{"agent.image.tag", "controller.image.tag", "builds.builderImage.tag"}
		region = "global.region"
		args = append(args, "--set", "gateway-helm.enabled=false")
	}
	args = append(args, "--set", region+"=us-ca-1")
	for _, component := range components {
		args = append(args, "--set", component+"=validation@sha256:"+strings.Repeat("a", 64))
	}
	return args
}
