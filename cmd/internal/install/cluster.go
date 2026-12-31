package install

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"

	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/chart/common"
	"helm.sh/helm/v4/pkg/kube"
	helmrelease "helm.sh/helm/v4/pkg/release/v1"
	"helm.sh/helm/v4/pkg/storage/driver"
	"k8s.io/cli-runtime/pkg/genericclioptions"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/team-loco/loco/internal/platformrelease"
)

const (
	// versionLabel is the Helm release label holding the Loco version that installed a chart.
	versionLabel = "platform.loco.io/release"
	// chartLabel is the Helm release label holding the start of the installed chart's digest.
	chartLabel   = "platform.loco.io/chart"
	fieldManager = "locoadm"
	// clientQPS and clientBurst fit the bursts of reads Helm makes while it waits for a chart.
	clientQPS   = 50
	clientBurst = 300
)

// Cluster is the Kubernetes cluster behind one kubeconfig context.
type Cluster struct {
	context string
	config  *rest.Config
	client  kubernetes.Interface
	dynamic dynamic.Interface
	// Charts renders for the cluster's Kubernetes version.
	*Charts
	// nodeCheckTimeout bounds how long CheckNodes waits for its Pods.
	nodeCheckTimeout time.Duration
	// lease is the one Hold has; nil outside it.
	lease atomic.Pointer[lease]
}

// Connect loads kubeContext from the kubeconfig.
func Connect(kubeContext string) (*Cluster, error) {
	// The helm command owns the fields it applies under this name. Under another one, helm rollback conflicts.
	kube.ManagedFieldsManager = "helm"
	cluster := &Cluster{context: kubeContext, nodeCheckTimeout: nodeCheckTimeout}
	cluster.Charts = newCharts(cluster.serverVersion)
	var err error
	if cluster.config, err = cluster.flags("").ToRESTConfig(); err != nil {
		return nil, fmt.Errorf("load Kubernetes context %s: %w", kubeContext, err)
	}
	if cluster.client, err = kubernetes.NewForConfig(cluster.config); err != nil {
		return nil, fmt.Errorf("initialize Kubernetes client: %w", err)
	}
	if cluster.dynamic, err = dynamic.NewForConfig(cluster.config); err != nil {
		return nil, fmt.Errorf("initialize Kubernetes client: %w", err)
	}
	return cluster, nil
}

func (c *Cluster) Config() *rest.Config { return c.config }

func (c *Cluster) flags(namespace string) *genericclioptions.ConfigFlags {
	flags := genericclioptions.NewConfigFlags(true)
	flags.Context = &c.context
	flags.Namespace = &namespace
	flags.WrapConfigFn = func(config *rest.Config) *rest.Config {
		config.QPS, config.Burst = clientQPS, clientBurst
		config.WarningHandler = rest.NoWarnings{}
		config.Wrap(func(next http.RoundTripper) http.RoundTripper { return fence{c, next} })
		return config
	}
	return flags
}

// helm returns Helm's client for the releases recorded in namespace. Its waits end when the Lease is lost.
func (c *Cluster) helm(namespace string) (*action.Configuration, error) {
	if held := c.lease.Load(); held != nil {
		return c.helmUntil(held.alive, namespace)
	}
	return c.helmUntil(context.Background(), namespace)
}

// helmUntil returns Helm's client for one operation, whose waits end with ctx. An operation takes no context itself:
// after a cancellation Helm returns while its work goes on, and that work can still record the release as pending.
func (c *Cluster) helmUntil(ctx context.Context, namespace string) (*action.Configuration, error) {
	configuration := action.NewConfiguration(action.ConfigurationSetLogger(slog.DiscardHandler))
	if err := configuration.Init(c.flags(namespace), namespace, "secret"); err != nil {
		return nil, fmt.Errorf("initialize Helm: %w", err)
	}
	client, ok := configuration.KubeClient.(*kube.Client)
	if !ok {
		return nil, fmt.Errorf("initialize Helm: unexpected client %T", configuration.KubeClient)
	}
	client.WaitContext = ctx //nolint:staticcheck // kube.LegacyStrategy reads no other context.
	return configuration, nil
}

// Installed reads a release from Helm's records: the Loco version that installed it and its values.
// The version is empty when locoadm did not install the release.
func (c *Cluster) Installed(release string) (version string, userValues map[string]any, ok bool, err error) {
	chart, known := platformrelease.Lookup(release)
	if !known {
		return "", nil, false, fmt.Errorf("unknown release %s", release)
	}
	configuration, err := c.helm(chart.Namespace)
	if err != nil {
		return "", nil, false, err
	}
	record, found, err := lastRevision(configuration, release)
	if err != nil || !found {
		return "", nil, false, err
	}
	return record.Labels[versionLabel], record.Config, true, nil
}

// lastRevision returns the newest revision of a release, if Helm has one.
func lastRevision(configuration *action.Configuration, name string) (*helmrelease.Release, bool, error) {
	found, err := configuration.Releases.Last(name)
	if errors.Is(err, driver.ErrReleaseNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read Helm release %s: %w", name, err)
	}
	record, ok := found.(*helmrelease.Release)
	if !ok {
		return nil, false, fmt.Errorf("read Helm release %s: unexpected record %T", name, found)
	}
	return record, true, nil
}

// serverVersion reads the cluster's Kubernetes version.
func (c *Cluster) serverVersion() (*common.KubeVersion, error) {
	version, err := c.client.Discovery().ServerVersion()
	if err != nil {
		return nil, fmt.Errorf("read the cluster's Kubernetes version: %w", err)
	}
	return &common.KubeVersion{Version: version.GitVersion, Major: version.Major, Minor: version.Minor}, nil
}
