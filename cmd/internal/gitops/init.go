// Package gitops writes the settings and Secrets of a new installation.
package gitops

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	example "github.com/team-loco/loco/examples/gitops"
)

type InitOptions struct {
	Output string
	// SingleCluster runs the control plane and the worker on the cluster Name.
	SingleCluster bool
	Name          string
	// Flux writes a GitOps repository for Flux, which pins Bundle, in place of files for locoadm install.
	Flux   bool
	Bundle string
}

const (
	controlPlaneDir = "clusters/control-plane"
	workerDir       = "clusters/worker-staging"
	workerValues    = "/values/loco-worker.yaml"
	sealKeyBytes    = 32
)

var clusterName = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// Init writes a new installation's starter settings and generated credentials to a new directory.
func Init(options InitOptions) error {
	if options.SingleCluster && !clusterName.MatchString(options.Name) {
		return errors.New("set --name to at most 63 lowercase letters, digits and hyphens")
	}
	repository, pin, err := parseBundle(options)
	if err != nil {
		return err
	}
	files, err := exampleFiles(strings.NewReplacer(
		"oci://ghcr.io/team-loco/loco/platform", repository,
		"sha256:"+strings.Repeat("0", 64), "sha256:"+pin,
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
	if options.SingleCluster {
		singleCluster(files, options.Name)
	}
	if !options.Flux {
		return writeInstallation(files, options)
	}
	return write(options.Output, files)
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

// exampleFiles returns the example repository's files with replacements applied.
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

// singleCluster combines the two example clusters into one that runs both releases.
func singleCluster(files map[string][]byte, name string) {
	files["bases/all/kustomization.yaml"] = files["bases/control-plane/kustomization.yaml"]
	files["bases/all/loco.yaml"] = bytes.ReplaceAll(
		files["bases/control-plane/loco.yaml"], []byte("./control-plane"), []byte("./all"))

	worker, _, _ := bytes.Cut(files[workerDir+workerValues], []byte("certManager:\n"))
	cluster := path.Join("clusters", name)
	combined := map[string][]byte{
		cluster + workerValues:          append(bytes.Clone(worker), sharedIssuer...),
		cluster + "/kustomization.yaml": fmt.Appendf(nil, combinedKustomization, name),
	}
	for _, file := range slices.Collect(maps.Keys(files)) {
		if !strings.HasPrefix(file, "clusters/") {
			continue
		}
		relative, ok := strings.CutPrefix(file, controlPlaneDir+"/")
		if ok && relative != "kustomization.yaml" {
			combined[path.Join(cluster, relative)] = files[file]
		}
		delete(files, file)
	}
	maps.Copy(files, combined)
	files["README.md"] = fmt.Appendf(nil, combinedReadme, name)
}

const combinedKustomization = `apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - ../../releases/control-plane.yaml
  - ../../bases/all
configMapGenerator:
  - name: loco-control-plane-values
    namespace: flux-system
    files:
      - values.yaml=values/loco-control-plane.yaml
  - name: loco-worker-values
    namespace: flux-system
    files:
      - values.yaml=values/loco-worker.yaml
generatorOptions:
  disableNameSuffixHash: true
patches:
  - target: {kind: Kustomization, name: loco-cluster-config}
    patch: |-
      - op: replace
        path: /spec/path
        value: ./clusters/%s/config
`

const combinedReadme = `# Loco single-cluster repository

This repository installs a control plane and worker on one cluster through Flux.

Before you bootstrap Flux:

- Edit clusters/%[1]s/values/ and clusters/%[1]s/config/api-env.yaml. Replace every example.com value and fill
  in every empty one.
- Encrypt the Secret files in clusters/%[1]s/config/, which are plaintext, or supply the named Secrets through
  External Secrets. Keep the seal key in offline custody.

Bootstrap Flux 2.10.0 or later against clusters/%[1]s. The combined base selects the bundle's ./all entry point.
releases/control-plane.yaml pins its bundle digest.

Use locoadm cluster create with --kube-context to deliver the worker join token after Flux bootstrap.

See https://docs.loco.build/reference/installation for enrollment, upgrades and recovery.
`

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
