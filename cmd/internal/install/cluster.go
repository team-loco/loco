package install

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"helm.sh/helm/v4/pkg/action"
	helmrelease "helm.sh/helm/v4/pkg/release/v1"
	"helm.sh/helm/v4/pkg/storage/driver"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/client-go/rest"
)

// versionLabel is the Helm release label holding the Loco version that installed a chart.
const versionLabel = "platform.loco.io/release"

var errNotImplemented = errors.New("not implemented")

// Cluster is the Kubernetes cluster behind one kubeconfig context.
type Cluster struct {
	context string
	config  *rest.Config
}

// Connect loads kubeContext from the kubeconfig.
func Connect(kubeContext string) (*Cluster, error) {
	cluster := &Cluster{context: kubeContext}
	config, err := cluster.flags("").ToRESTConfig()
	if err != nil {
		return nil, fmt.Errorf("load Kubernetes context %s: %w", kubeContext, err)
	}
	cluster.config = config
	return cluster, nil
}

func (c *Cluster) Config() *rest.Config { return c.config }

func (c *Cluster) flags(namespace string) *genericclioptions.ConfigFlags {
	flags := genericclioptions.NewConfigFlags(true)
	flags.Context = &c.context
	flags.Namespace = &namespace
	return flags
}

// helm returns Helm's client for the releases recorded in namespace.
func (c *Cluster) helm(namespace string) (*action.Configuration, error) {
	configuration := action.NewConfiguration(action.ConfigurationSetLogger(slog.DiscardHandler))
	if err := configuration.Init(c.flags(namespace), namespace, "secret"); err != nil {
		return nil, fmt.Errorf("initialize Helm: %w", err)
	}
	return configuration, nil
}

// Installed reads a release from Helm's records: the Loco version that installed it and its values.
// The version is empty when locoadm did not install the release.
func (c *Cluster) Installed(release string) (version string, userValues map[string]any, ok bool, err error) {
	for _, step := range Steps() {
		if step.Release != release {
			continue
		}
		configuration, helmErr := c.helm(step.Namespace)
		if helmErr != nil {
			return "", nil, false, helmErr
		}
		record, recordErr := lastRelease(configuration, release)
		if recordErr != nil || record == nil {
			return "", nil, false, recordErr
		}
		return record.Labels[versionLabel], record.Config, true, nil
	}
	return "", nil, false, fmt.Errorf("unknown release %s", release)
}

// lastRelease returns the newest revision of a release, or nil when Helm has none.
func lastRelease(configuration *action.Configuration, name string) (*helmrelease.Release, error) {
	found, err := configuration.Releases.Last(name)
	if errors.Is(err, driver.ErrReleaseNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read Helm release %s: %w", name, err)
	}
	record, ok := found.(*helmrelease.Release)
	if !ok {
		return nil, fmt.Errorf("read Helm release %s: unexpected record %T", name, found)
	}
	return record, nil
}

// Check runs every check that can stop an installation and changes nothing.
func (*Cluster) Check(_ context.Context, _ Directory, _ Release) error {
	return errNotImplemented
}

// ApplyObjects applies Namespaces and creates Secrets. It never changes a Secret that exists.
func (*Cluster) ApplyObjects(_ context.Context, _ []*unstructured.Unstructured) error {
	return errNotImplemented
}

// ApplyCRDs applies the release's Loco and Gateway API CRDs.
func (*Cluster) ApplyCRDs(_ context.Context, _ Release) error {
	return errNotImplemented
}

// Apply installs or upgrades one chart and waits for it. A failed upgrade is rolled back.
func (*Cluster) Apply(_ context.Context, _ Step, _ map[string]any, _ Release) error {
	return errNotImplemented
}
