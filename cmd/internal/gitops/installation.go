package gitops

import (
	"fmt"
	"maps"
	"path"
	"strings"

	"helm.sh/helm/v4/pkg/chart/v2/loader"
	"sigs.k8s.io/yaml"
)

// SolversURL is the documentation of the certificate solvers an operator configures.
const SolversURL = "https://docs.loco.build/reference/installation#configure-certificate-solvers"

// writeInstallation writes the directories locoadm install reads: for each cluster in the repository, one complete
// values file per Helm release and the cluster's manifests under secrets/.
func writeInstallation(repository map[string][]byte, options InitOptions) error {
	files := map[string][]byte{"README.md": installationReadme(options)}
	for name, data := range repository {
		file, ok := strings.CutPrefix(name, "clusters/")
		if !ok {
			continue
		}
		cluster, file, _ := strings.Cut(file, "/")
		if !options.SingleCluster && cluster == path.Base(workerDir) {
			cluster = "worker"
		}
		if release, isValues := strings.CutPrefix(file, "values/"); isValues {
			role := strings.TrimSuffix(strings.TrimPrefix(release, "loco-"), ".yaml")
			values, err := mergeValues(repository[path.Join("bases", role, "values", "values.yaml")], data)
			if err != nil {
				return err
			}
			files[path.Join(cluster, release)] = values
		}
		if manifest, isConfig := strings.CutPrefix(file, "config/"); isConfig && manifest != "kustomization.yaml" {
			manifests, err := renderYAML(data, removeFluxAnnotations)
			if err != nil {
				return err
			}
			files[path.Join(cluster, "secrets", manifest)] = manifests
		}
	}
	if options.SingleCluster {
		return write(options.Output, files)
	}
	return write(options.Output, files, "worker/secrets")
}

// removeFluxAnnotations drops the settings Flux reads from a manifest's annotations.
func removeFluxAnnotations(manifest map[string]any) {
	metadata, ok := manifest["metadata"].(map[string]any)
	if !ok {
		return
	}
	annotations, ok := metadata["annotations"].(map[string]any)
	if !ok {
		return
	}
	maps.DeleteFunc(annotations, func(name string, _ any) bool { return strings.Contains(name, ".fluxcd.io/") })
	if len(annotations) == 0 {
		delete(metadata, "annotations")
	}
}

// mergeValues returns base with overrides applied the way Helm layers one values file over another.
func mergeValues(base, overrides []byte) ([]byte, error) {
	var values, layer map[string]any
	if err := yaml.Unmarshal(base, &values); err != nil {
		return nil, err
	}
	if err := yaml.Unmarshal(overrides, &layer); err != nil {
		return nil, err
	}
	return yaml.Marshal(loader.MergeMaps(values, layer))
}

func installationReadme(options InitOptions) []byte {
	const readme = `# Loco installation

%s

Secrets are plaintext. Keep this directory private, and encrypt the Secrets before committing them.
Keep an offline copy of %s/secrets/openbao-seal.yaml. Without its key, the secrets Loco stores
cannot be read.

Before installing:

%s- Set certManager.issuer.solvers in %s
  to the ACME solver for your DNS provider, and add the Secret it reads to secrets/. Example:
  ` + SolversURL + `

Then run, from this directory:

%s

See https://docs.loco.build/reference/installation for every setting.
`
	registry := ""
	if options.Registry == "" {
		registry = "- Set api.registry.service in loco-control-plane.yaml to the service name your registry\n" +
			"  requests tokens for.\n"
	}
	if options.SingleCluster {
		return fmt.Appendf(nil, readme,
			fmt.Sprintf(`One cluster runs the control plane and the worker:

- %[1]s/loco-control-plane.yaml: Helm values of the control plane
- %[1]s/loco-worker.yaml: Helm values of the worker
- %[1]s/secrets/: Kubernetes manifests applied to the cluster`, options.Name),
			options.Name,
			registry,
			options.Name+"/loco-control-plane.yaml",
			"    locoadm install ./"+options.Name+" --kube-context CONTEXT")
	}
	return fmt.Appendf(nil, readme,
		`Each directory configures one cluster:

- control-plane/loco-control-plane.yaml: Helm values of the control plane
- worker/loco-worker.yaml: Helm values of the worker
- control-plane/secrets/ and worker/secrets/: Kubernetes manifests applied to that cluster`,
		"control-plane",
		registry,
		"both values files",
		`    locoadm install ./control-plane --kube-context CONTROL_PLANE_CONTEXT
    locoadm install ./worker --kube-context WORKER_CONTEXT`)
}
