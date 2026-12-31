// Package starter writes the starter settings and generated credentials of a new installation.
package starter

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	example "github.com/team-loco/loco/examples/gitops"
	"github.com/team-loco/loco/internal/platformrelease"
)

// Options selects the directories Init writes.
type Options struct {
	Output string
	// SingleCluster runs the control plane and the worker on the cluster Name.
	SingleCluster bool
	Name          string
}

const (
	controlPlaneDirectory = "control-plane"
	workerDirectory       = "worker"
	workerValues          = "loco-worker.yaml"
	sealKeyBytes          = 32

	// SolversURL is the documentation of the certificate solvers an operator configures.
	SolversURL = "https://docs.loco.build/reference/installation#configure-certificate-solvers"
)

var clusterName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Init writes the directories locoadm install reads to a new directory: for each cluster, one values file per Loco
// chart and the cluster's manifests under secrets/.
func Init(options Options) error {
	if options.SingleCluster && !clusterName.MatchString(options.Name) {
		return errors.New("set --name to at most 63 lowercase letters, digits and hyphens")
	}
	files, err := exampleFiles(strings.NewReplacer(
		"example-operator-password", randomHex(),
		"example-migrator-password", randomHex(),
		"example-ingest-password", randomHex(),
		"example-reader-password", randomHex(),
		"example-token", randomHex(),
		base64.StdEncoding.EncodeToString(make([]byte, sealKeyBytes)), sealKey(),
	))
	if err != nil {
		return err
	}
	var directories []string
	if options.SingleCluster {
		files = singleCluster(files, options.Name)
	} else {
		directories = []string{workerDirectory + "/secrets"}
	}
	files["README.md"] = readme(options)
	return write(options.Output, files, directories...)
}

// exampleFiles returns the example repository's values and Secrets with replacements applied.
func exampleFiles(replacements *strings.Replacer) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := fs.WalkDir(example.Files, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := example.Files.ReadFile(name)
		files[name] = []byte(replacements.Replace(string(data)))
		return err
	})
	return files, err
}

// sharedIssuer is the worker's certificate setting on a cluster whose control plane creates the issuer.
const sharedIssuer = `certManager:
  issuer:
    # The loco-control-plane chart creates the issuer on this cluster.
    create: false
`

// gatewayService is the Service Envoy Gateway creates for the control plane's Gateway, named after gateway.name in the
// loco-control-plane chart.
const gatewayService = "loco-control-plane"

// sharedAddress is the worker's agent setting on a cluster whose control plane runs beside it.
const sharedAddress = `agent:
  # The Service of the control plane's gateway, which the agent connects to for env.CONTROL_PLANE_URL. Remove it to
  # connect to the URL's public address, such as when loco-control-plane.yaml sets gateway.proxyProtocol, or when only
  # an outside proxy such as a CDN trusts the gateway's certificate.
  controlPlaneAddress: ` + gatewayService + "." + platformrelease.Namespace + `.svc:443
`

// singleCluster moves both clusters' files into the directory name.
func singleCluster(files map[string][]byte, name string) map[string][]byte {
	combined := map[string][]byte{}
	for file, data := range files {
		_, relative, _ := strings.Cut(file, "/")
		if relative == workerValues {
			settings, _, _ := bytes.Cut(data, []byte("certManager:\n"))
			settings = bytes.Replace(settings, []byte("agent:\n"), []byte(sharedAddress), 1)
			data = slices.Concat(settings, []byte(sharedIssuer))
		}
		combined[path.Join(name, relative)] = data
	}
	return combined
}

func readme(options Options) []byte {
	const text = `# Loco installation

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
		return fmt.Appendf(nil, text,
			fmt.Sprintf(`One cluster runs the control plane and the worker:

- %[1]s/loco-control-plane.yaml: Helm values of the control plane
- %[1]s/loco-worker.yaml: Helm values of the worker
- %[1]s/secrets/: Kubernetes manifests applied to the cluster`, options.Name),
			options.Name,
			"    locoadm install ./"+options.Name+" --kube-context CONTEXT")
	}
	return fmt.Appendf(nil, text,
		`Each directory configures one cluster:

- control-plane/loco-control-plane.yaml: Helm values of the control plane
- worker/loco-worker.yaml: Helm values of the worker
- control-plane/secrets/ and worker/secrets/: Kubernetes manifests applied to that cluster`,
		controlPlaneDirectory,
		`    locoadm install ./control-plane --kube-context CONTROL_PLANE_CONTEXT
    locoadm install ./worker --kube-context WORKER_CONTEXT`)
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

func sealKey() string {
	data := make([]byte, sealKeyBytes)
	_, _ = rand.Read(data)
	return base64.StdEncoding.EncodeToString(data)
}
