package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"helm.sh/helm/v4/pkg/action"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	"helm.sh/helm/v4/pkg/kube"
	helmcommon "helm.sh/helm/v4/pkg/release/common"
	helmrelease "helm.sh/helm/v4/pkg/release/v1"
	"helm.sh/helm/v4/pkg/storage/driver"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// chartTimeout bounds one Helm operation, its wait included.
	chartTimeout = 15 * time.Minute
	// diagnoseTimeout bounds reading why a chart failed.
	diagnoseTimeout = 15 * time.Second
	// chartLabelLength keeps the digest within the 63 characters a label may hold.
	chartLabelLength = 32
	// maxRevisions is how many revisions of a release Helm keeps.
	maxRevisions = 10

	metricsServer = "metrics-server"
)

// Apply installs or upgrades one chart with the operator's values and waits for it. It skips a chart already
// deployed with these values and Secrets, and a prerequisite the cluster runs without locoadm. A failed upgrade of a
// working release is rolled back. It calls begin before it changes the chart, and not when it skips one.
func (c *Cluster) Apply(
	ctx context.Context, step Step, values map[string]any, release Release, begin func(),
) error {
	configuration, err := c.helm(step.Namespace)
	if err != nil {
		return err
	}
	record, found, err := lastRevision(configuration, step.Release)
	if err != nil {
		return err
	}
	external, err := c.external(ctx, step, record, release)
	if err != nil || external {
		return err
	}
	if found {
		if err = checkPending(record); err != nil {
			return err
		}
		if record.Info.Status.IsPending() {
			record.SetStatus(helmcommon.StatusFailed, "Interrupted")
			if err = configuration.Releases.Update(record); err != nil {
				return fmt.Errorf("record the interrupted operation on %s: %w", step.Release, err)
			}
		}
	}
	content, err := c.chart(ctx, step, release)
	if err != nil {
		return err
	}
	values = fixValues(content, values, step.Values())
	labels := chartLabels(step, release)
	if found {
		same, sameErr := c.deployed(ctx, record, values, labels)
		if sameErr != nil || same {
			return sameErr
		}
	}
	begin()
	if step.AppliesCRDs {
		for _, crd := range content.CRDObjects() {
			crds, decodeErr := decodeObjects(crd.File.Data)
			if decodeErr != nil {
				return fmt.Errorf("read %s of %s: %w", crd.Name, step.Release, decodeErr)
			}
			if err = c.applyCRDs(ctx, crds); err != nil {
				return err
			}
		}
	}
	bounded, cancel := context.WithTimeout(ctx, chartTimeout)
	defer cancel()
	renderer := checksums{bounded, c, step.Namespace}
	var upgraded *helmrelease.Release
	if found {
		upgraded, err = upgradeChart(bounded, configuration, step, content, values, labels, renderer)
	} else {
		err = installChart(bounded, configuration, step, content, values, labels, renderer)
	}
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("%s was interrupted: %w", step.Release, ctx.Err())
	}
	err = errors.Join(fmt.Errorf("%s failed: %w", step.Release, err), c.unready(ctx, step))
	if upgraded == nil {
		return err
	}
	return errors.Join(err, rollback(configuration, upgraded))
}

func installChart(
	ctx context.Context,
	configuration *action.Configuration,
	step Step,
	content *chart.Chart,
	values map[string]any,
	labels map[string]string,
	renderer checksums,
) error {
	install := action.NewInstall(configuration)
	install.ReleaseName, install.Namespace = step.Release, step.Namespace
	install.SkipCRDs = true
	install.WaitStrategy, install.WaitForJobs, install.Timeout = kube.LegacyStrategy, true, chartTimeout
	install.Labels = labels
	install.PostRenderer, install.PostRenderStrategy = renderer, action.PostRenderStrategyNoHooks
	_, err := install.RunWithContext(ctx, content, values)
	return err
}

// upgradeChart returns the revision it attempted, also when it fails. The revision is nil when Helm made none.
func upgradeChart(
	ctx context.Context,
	configuration *action.Configuration,
	step Step,
	content *chart.Chart,
	values map[string]any,
	labels map[string]string,
	renderer checksums,
) (*helmrelease.Release, error) {
	upgrade := action.NewUpgrade(configuration)
	upgrade.Namespace, upgrade.ResetValues, upgrade.MaxHistory = step.Namespace, true, maxRevisions
	upgrade.SkipCRDs = true
	upgrade.WaitStrategy, upgrade.WaitForJobs, upgrade.Timeout = kube.LegacyStrategy, true, chartTimeout
	upgrade.Labels = labels
	upgrade.PostRenderer, upgrade.PostRenderStrategy = renderer, action.PostRenderStrategyNoHooks
	result, err := upgrade.RunWithContext(ctx, step.Release, content, values)
	revision, ok := result.(*helmrelease.Release)
	if !ok {
		return nil, err
	}
	return revision, err
}

// rollback undoes a failed upgrade by returning to the last deployed revision, if there is one. It does nothing
// when the newest revision is another run's.
func rollback(configuration *action.Configuration, failed *helmrelease.Release) error {
	last, found, err := lastRevision(configuration, failed.Name)
	if err != nil {
		return err
	}
	// Another run can record the same number when this upgrade failed before Helm stored it.
	recorded := found && last.Version == failed.Version
	if !recorded || !last.Info.LastDeployed.Equal(failed.Info.LastDeployed) {
		return nil
	}
	previous, err := configuration.Releases.Deployed(failed.Name)
	if errors.Is(err, driver.ErrNoDeployedReleases) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the deployed revision of %s: %w", failed.Name, err)
	}
	record, ok := previous.(*helmrelease.Release)
	if !ok {
		return fmt.Errorf("read Helm release %s: unexpected record %T", failed.Name, previous)
	}
	fmt.Fprintf(
		os.Stderr,
		"%s failed; rolling back to revision %d. Ctrl-C does not stop the rollback.\n",
		failed.Name,
		record.Version,
	)
	undo := action.NewRollback(configuration)
	undo.Version, undo.MaxHistory = record.Version, maxRevisions
	undo.WaitStrategy, undo.WaitForJobs, undo.Timeout = kube.LegacyStrategy, true, chartTimeout
	if err = undo.Run(failed.Name); err != nil {
		return fmt.Errorf("roll back %s to revision %d: %w", failed.Name, record.Version, err)
	}
	return fmt.Errorf("%s is back on its previous revision", failed.Name)
}

// chartLabels identify the version and the chart a revision installs.
func chartLabels(step Step, release Release) map[string]string {
	_, digest, _ := strings.Cut(release.Artifacts[step.Artifact], "@sha256:")
	return map[string]string{versionLabel: release.Version, chartLabel: digest[:min(len(digest), chartLabelLength)]}
}

// fixValues makes the fixed settings the chart's own defaults and returns the operator's values without them,
// so Helm's record of the operator's values never carries one into a later release.
func fixValues(content *chart.Chart, values, fixed map[string]any) map[string]any {
	content.Values = loader.MergeMaps(content.Values, fixed)
	return without(values, fixed)
}

func without(values, fixed map[string]any) map[string]any {
	kept := map[string]any{}
	for key, value := range values {
		remove, isFixed := fixed[key]
		nested, isMap := value.(map[string]any)
		fixedNested, isFixedMap := remove.(map[string]any)
		if isMap && isFixedMap {
			value = without(nested, fixedNested)
		} else if isFixed {
			continue
		}
		kept[key] = value
	}
	return kept
}

// deployed reports whether a revision finished with this version, this chart, these values and the Secrets on the
// cluster.
func (c *Cluster) deployed(
	ctx context.Context,
	record *helmrelease.Release,
	values map[string]any,
	labels map[string]string,
) (bool, error) {
	installed := record.Labels[versionLabel] == labels[versionLabel] && record.Labels[chartLabel] == labels[chartLabel]
	if record.Info.Status != helmcommon.StatusDeployed || !installed {
		return false, nil
	}
	if same, err := sameJSON(record.Config, values); err != nil || !same {
		return false, err
	}
	_, changed, err := c.stampChecksums(ctx, record.Namespace, record.Manifest)
	return !changed, err
}

func sameJSON(a, b map[string]any) (bool, error) {
	// Helm reads empty values back as nil.
	if len(a) == 0 && len(b) == 0 {
		return true, nil
	}
	first, err := json.Marshal(a)
	if err != nil {
		return false, err
	}
	second, err := json.Marshal(b)
	return bytes.Equal(first, second), err
}

// unready names the containers in the chart's namespace that are not running or not ready, and why.
func (c *Cluster) unready(ctx context.Context, step Step) error {
	ctx, cancel := context.WithTimeout(ctx, diagnoseTimeout)
	defer cancel()
	pods, err := c.client.CoreV1().Pods(step.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("list the Pods in %s: %w", step.Namespace, err)
	}
	var problems []error
	metricsUnready := false
	for _, pod := range pods.Items {
		for _, condition := range pod.Status.Conditions {
			if condition.Type == corev1.PodScheduled && condition.Status == corev1.ConditionFalse {
				problems = append(problems, fmt.Errorf("pod %s is not scheduled: %s", pod.Name, condition.Message))
			}
		}
		for _, status := range append(pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses...) {
			if waiting := status.State.Waiting; waiting != nil && waiting.Reason != "PodInitializing" {
				problems = append(problems, fmt.Errorf(
					"pod %s container %s: %s",
					pod.Name,
					status.Name,
					strings.TrimSuffix(waiting.Reason+": "+waiting.Message, ": "),
				))
			}
			if status.State.Running != nil && !status.Ready {
				problems = append(problems, fmt.Errorf("pod %s container %s is not ready", pod.Name, status.Name))
				metricsUnready = metricsUnready || status.Name == metricsServer
			}
		}
	}
	if metricsUnready {
		problems = append(problems, errors.New(
			"metrics-server is ready once it reads metrics from a kubelet; the likely cause is kubelet serving "+
				"certificates the cluster CA did not sign. Sign them with that CA, or skip their verification with "+
				"metrics-server.args: [--kubelet-insecure-tls] in loco-worker.yaml",
		))
	}
	return errors.Join(problems...)
}

func (c *Cluster) chart(ctx context.Context, step Step, release Release) (*chart.Chart, error) {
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
