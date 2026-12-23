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
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

const (
	controlPlaneChart = "loco-control-plane"
	workerChart       = "loco-worker"
)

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
	clusters := []struct{ name, chart string }{
		{"control-plane", controlPlaneChart},
		{"worker-staging", workerChart},
	}
	synthetic := []byte(`apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: {name: example, namespace: flux-system}
spec:
  interval: 5m
  sourceRef: {kind: GitRepository, name: flux-system}
  path: ./
  prune: true
`)
	spec := filepath.Join(scratch, "root.yaml")
	if err = os.WriteFile(spec, synthetic, 0600); err != nil {
		return err
	}
	var resources bytes.Buffer
	if err = checkSingleCluster(ctx, root, scratch, spec, &resources); err != nil {
		return err
	}
	var chartCommands [][]string
	for _, cluster := range clusters {
		dir := filepath.Join(example, "clusters", cluster.name)
		if err = buildCluster(ctx, root, spec, example, dir, &resources); err != nil {
			return err
		}
		args := chartArgs(root, cluster.chart,
			filepath.Join(example, "bases", strings.TrimPrefix(cluster.chart, "loco-"), "values", "values.yaml"),
			filepath.Join(dir, "values", cluster.chart+".yaml"))
		chartCommands = append(chartCommands, args)
	}
	cohorts, listErr := filepath.Glob(filepath.Join(example, "releases", "*.yaml"))
	if listErr != nil {
		return listErr
	}
	for _, path := range cohorts {
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		resources.Write(data)
		resources.WriteString("\n---\n")
	}
	_, validationErr := command(ctx, root, resources.Bytes(), "kubeconform", "-strict", "-summary",
		"-kubernetes-version", strings.TrimPrefix(client.ClientVersion.GitVersion, "v"),
		"-schema-location", "default", "-schema-location",
		filepath.Join(scratch, "{{.Group}}", "{{.ResourceKind}}_{{.ResourceAPIVersion}}.json"))
	if validationErr != nil {
		return validationErr
	}
	for _, args := range chartCommands {
		if err = checkStableRender(ctx, root, args); err != nil {
			return err
		}
	}
	if err = checkCombinedCharts(ctx, root, filepath.Join(scratch, "combined")); err != nil {
		return err
	}
	return checkInstallations(ctx, root, scratch)
}

// checkStableRender fails when two renders of the same values differ, as they do when a template generates a value.
func checkStableRender(ctx context.Context, root string, args []string) error {
	first, err := command(ctx, root, nil, "helm", args...)
	if err != nil {
		return err
	}
	second, err := command(ctx, root, nil, "helm", args...)
	if err != nil {
		return err
	}
	if !bytes.Equal(first, second) {
		return fmt.Errorf("two renders of chart %s with the same values differ", args[1])
	}
	return nil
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

func checkSingleCluster(ctx context.Context, root, scratch, spec string, resources *bytes.Buffer) error {
	output := filepath.Join(scratch, "combined")
	if err := initialize(ctx, root, scratch, output, "--single-cluster", "--name", "combined",
		"--flux", "--bundle", "oci://registry.test/platform@sha256:"+strings.Repeat("a", 64)); err != nil {
		return err
	}
	cluster := filepath.Join(output, "clusters", "combined")
	return buildCluster(ctx, root, spec, output, cluster, resources)
}

// initialize runs locoadm init with flags added to the settings every installation needs.
func initialize(ctx context.Context, root, scratch, output string, flags ...string) error {
	env := filepath.Join(scratch, "api.env")
	if err := os.WriteFile(env, []byte("DATABASE_URL=postgres://fixture\n"), 0600); err != nil {
		return err
	}
	args := []string{
		"-C", "cmd", "run", "./locoadm", "init",
		"--output", output,
		"--api", "https://api.test",
		"--web", "https://console.test",
		"--domain", "apps.test",
		"--ingest", "ingest.test",
		"--region", "us-ca-1",
		"--admin", "admin@test.local",
		"--api-env-file", env,
	}
	_, err := command(ctx, root, nil, "go", append(args, flags...)...)
	return err
}

// checkInstallations renders both charts with the values locoadm init writes for every combination of its flags.
func checkInstallations(ctx context.Context, root, scratch string) error {
	combinations := [][]string{nil}
	for _, flags := range [][]string{
		{"--single-cluster", "--name", "installation"}, {"--postgres"}, {"--registry", "registry.test"},
	} {
		for _, combination := range combinations {
			combinations = append(combinations, slices.Concat(combination, flags))
		}
	}
	for i, flags := range combinations {
		output := filepath.Join(scratch, fmt.Sprintf("installation-%d", i))
		if err := initialize(ctx, root, scratch, output, flags...); err != nil {
			return err
		}
		for _, chart := range []string{controlPlaneChart, workerChart} {
			values, err := filepath.Glob(filepath.Join(output, "*", chart+".yaml"))
			if err != nil {
				return err
			}
			if len(values) != 1 {
				return fmt.Errorf("locoadm init %v writes %d %s values files, want one", flags, len(values), chart)
			}
			args := append(chartArgs(root, chart, values[0]), "--set-json", solvers)
			if _, err = command(ctx, root, nil, "helm", args...); err != nil {
				return fmt.Errorf("locoadm init %v: %w", flags, err)
			}
		}
	}
	return nil
}

// buildCluster checks a cluster's release cohort and appends its rendered Flux kustomizations to resources.
func buildCluster(ctx context.Context, root, spec, repo, cluster string, resources *bytes.Buffer) error {
	if err := checkCohort(repo, cluster); err != nil {
		return err
	}
	for _, path := range []string{cluster, filepath.Join(cluster, "config")} {
		built, err := command(
			ctx,
			root,
			nil,
			"flux",
			"build",
			"kustomization",
			"example",
			"--dry-run",
			"--path",
			path,
			"--kustomization-file",
			spec,
		)
		if err != nil {
			return err
		}
		resources.Write(built)
		resources.WriteString("\n---\n")
	}
	return nil
}

// solvers is the certificate setting locoadm init leaves to the operator.
const solvers = `certManager.issuer.solvers=[{"dns01":{"webhook":{"groupName":"acme.test","solverName":"check"}}}]`

func checkCombinedCharts(ctx context.Context, root, output string) error {
	issuers := 0
	for _, role := range []string{"control-plane", "worker"} {
		chart := "loco-" + role
		args := chartArgs(root, chart, filepath.Join(output, "bases", role, "values", "values.yaml"),
			filepath.Join(output, "clusters", "combined", "values", chart+".yaml"))
		args = append(args, "--set-json", solvers)
		rendered, err := command(ctx, root, nil, "helm", args...)
		if err != nil {
			return err
		}
		issuers += bytes.Count(rendered, []byte("\nkind: ClusterIssuer\n"))
	}
	if issuers != 1 {
		return fmt.Errorf("combined installation renders %d ClusterIssuers, want one shared issuer", issuers)
	}

	return nil
}

func chartArgs(root, chart string, values ...string) []string {
	args := []string{
		"template",
		chart,
		filepath.Join(root, "charts", chart),
		"--namespace",
		"loco-system",
	}
	for _, path := range values {
		args = append(args, "-f", path)
	}
	components := []string{"api.image.tag", "ui.image.tag", "obsProxy.image.tag"}
	if chart == workerChart {
		components = []string{"agent.image.tag", "controller.image.tag", "builds.builderImage.tag"}
		args = append(args, "--set", "gateway-helm.enabled=false")
	}
	for _, component := range components {
		args = append(args, "--set", component+"=validation@sha256:"+strings.Repeat("a", 64))
	}
	return args
}

func checkCohort(repo, cluster string) error {
	data, err := os.ReadFile(filepath.Join(cluster, "kustomization.yaml"))
	if err != nil {
		return err
	}
	var root struct {
		Resources []string `yaml:"resources"`
	}
	if err = yaml.Unmarshal(data, &root); err != nil {
		return err
	}
	count := 0
	for _, resource := range root.Resources {
		path := filepath.Clean(filepath.Join(cluster, resource))
		if filepath.Dir(path) == filepath.Join(repo, "releases") && filepath.Ext(path) == ".yaml" {
			count++
		}
	}
	if count != 1 {
		return fmt.Errorf("cluster %s selects %d releases files; select exactly one cohort", cluster, count)
	}
	return nil
}
