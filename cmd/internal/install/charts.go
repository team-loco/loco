package install

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"

	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/chart/common"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	helmrelease "helm.sh/helm/v4/pkg/release/v1"

	"github.com/team-loco/loco/internal/platformrelease"
)

// Charts pulls the charts of a release and renders them for one Kubernetes version.
type Charts struct {
	// artifacts holds pulled artifacts by reference: the checks and the installation read the same ones.
	artifacts map[string][]byte
	// kubeVersion returns the Kubernetes version the charts render for.
	kubeVersion func() (*common.KubeVersion, error)
}

// NewCharts renders charts without a cluster, for the oldest Kubernetes version Loco supports.
func NewCharts() *Charts {
	return newCharts(func() (*common.KubeVersion, error) {
		return common.ParseKubeVersion(platformrelease.OldestKubernetes)
	})
}

func newCharts(kubeVersion func() (*common.KubeVersion, error)) *Charts {
	return &Charts{artifacts: map[string][]byte{}, kubeVersion: kubeVersion}
}

func (c *Charts) artifact(ctx context.Context, release Release, name string) ([]byte, error) {
	reference := release.Artifacts[name]
	if data, ok := c.artifacts[reference]; ok {
		return data, nil
	}
	data, err := pullLayer(ctx, reference)
	if err != nil {
		return nil, err
	}
	c.artifacts[reference] = data
	return data, nil
}

func (c *Charts) chart(ctx context.Context, step Step, release Release) (*chart.Chart, error) {
	data, err := c.artifact(ctx, release, step.Artifact)
	if err != nil {
		return nil, err
	}
	content, err := loader.LoadArchive(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("read chart %s: %w", step.Release, err)
	}
	return content, nil
}

// render renders a chart with the operator's values and returns its manifest, without reading a cluster's objects.
// It works before the chart's CRDs are installed.
func (c *Charts) render(ctx context.Context, step Step, values map[string]any, release Release) (string, error) {
	configuration := action.NewConfiguration(action.ConfigurationSetLogger(slog.DiscardHandler))
	return c.renderWith(ctx, configuration, action.DryRunClient, step, values, release)
}

func (c *Charts) renderWith(
	ctx context.Context,
	configuration *action.Configuration,
	strategy action.DryRunStrategy,
	step Step,
	values map[string]any,
	release Release,
) (string, error) {
	content, err := c.chart(ctx, step, release)
	if err != nil {
		return "", err
	}
	version, err := c.kubeVersion()
	if err != nil {
		return "", err
	}
	install := action.NewInstall(configuration)
	install.ReleaseName, install.Namespace = step.Release, step.Namespace
	install.DryRunStrategy, install.KubeVersion = strategy, version
	rendered, err := install.RunWithContext(ctx, content, fixValues(content, values, step.Values()))
	if err != nil {
		return "", fmt.Errorf("%s cannot be installed: %w", step.Release, err)
	}
	record, ok := rendered.(*helmrelease.Release)
	if !ok {
		return "", fmt.Errorf("render %s: unexpected record %T", step.Release, rendered)
	}
	return record.Manifest, nil
}
