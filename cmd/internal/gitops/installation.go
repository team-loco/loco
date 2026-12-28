package gitops

import (
	"bytes"
	"fmt"
	"path"
	"strings"
)

// SolversURL is the documentation of the certificate solvers an operator configures.
const SolversURL = "https://docs.loco.build/reference/installation#configure-certificate-solvers"

// fluxAnnotations are the annotations only Flux reads.
const fluxAnnotations = "  annotations:\n    kustomize.toolkit.fluxcd.io/prune: disabled\n"

// writeInstallation writes the directories locoadm install reads: for each cluster in the repository, one values file
// per Loco chart and the cluster's manifests under secrets/.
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
		directory, file := path.Split(file)
		switch {
		case directory == "values/":
			files[path.Join(cluster, file)] = data
		case directory == "config/" && file != "kustomization.yaml":
			files[path.Join(cluster, "secrets", file)] = bytes.ReplaceAll(data, []byte(fluxAnnotations), nil)
		}
	}
	if options.SingleCluster {
		return write(options.Output, files)
	}
	return write(options.Output, files, "worker/secrets")
}

func installationReadme(options InitOptions) []byte {
	const readme = `# Loco installation

%s

Before you install:

1. Edit both values files. Replace every example.com value and fill in every empty one, such as the region.
2. Edit %[2]s/secrets/api-env.yaml, which holds the database, the identity provider and the registry.
3. Set certManager.issuer.solvers to the solver of your DNS provider, and add the Secret it reads to secrets/:
   ` + SolversURL + `

Then run, from this directory:

%[3]s

It names every value that is still missing before it changes a cluster.

These are plain Helm values and Kubernetes manifests, so Helm and kubectl can install Loco without locoadm. Create the
loco-system and cert-manager namespaces before you apply secrets/:
https://docs.loco.build/reference/installation#install-the-charts-with-other-tools

The Secrets are plaintext. Keep this directory private, and encrypt the Secrets before committing them.
Keep an offline copy of %[2]s/secrets/openbao-seal.yaml. Without its key, the secrets Loco stores
cannot be read.

See https://docs.loco.build/reference/installation for every setting.
`
	if options.SingleCluster {
		return fmt.Appendf(nil, readme,
			fmt.Sprintf(`One cluster runs the control plane and the worker:

- %[1]s/loco-control-plane.yaml: Helm values of the control plane
- %[1]s/loco-worker.yaml: Helm values of the worker
- %[1]s/secrets/: Kubernetes manifests applied to the cluster`, options.Name),
			options.Name,
			"    locoadm install ./"+options.Name+" --kube-context CONTEXT")
	}
	return fmt.Appendf(nil, readme,
		`Each directory configures one cluster:

- control-plane/loco-control-plane.yaml: Helm values of the control plane
- worker/loco-worker.yaml: Helm values of the worker
- control-plane/secrets/ and worker/secrets/: Kubernetes manifests applied to that cluster`,
		"control-plane",
		`    locoadm install ./control-plane --kube-context CONTROL_PLANE_CONTEXT
    locoadm install ./worker --kube-context WORKER_CONTEXT`)
}
