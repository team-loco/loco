package install

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	modsemver "golang.org/x/mod/semver"
	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/chart/common"
	chartutil "helm.sh/helm/v4/pkg/chart/common/util"
	chart "helm.sh/helm/v4/pkg/chart/v2"
	helmcommon "helm.sh/helm/v4/pkg/release/common"
	helmrelease "helm.sh/helm/v4/pkg/release/v1"
	"helm.sh/helm/v4/pkg/storage/driver"
	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"

	"github.com/team-loco/loco/internal/platformrelease"
)

const (
	gatewayVersion = "gateway.networking.k8s.io/bundle-version"
	gatewayChannel = "gateway.networking.k8s.io/channel"
)

var helmReleaseResource = schema.GroupVersionResource{
	Group: "helm.toolkit.fluxcd.io", Version: "v2", Resource: "helmreleases",
}

var apiServiceResource = schema.GroupVersionResource{
	Group: "apiregistration.k8s.io", Version: "v1", Resource: "apiservices",
}

// CheckVersion fails when the cluster runs another Loco version, which only an upgrade may change. A version
// whose Loco charts never finished installing is not running, and a newer one may take over.
func (c *Cluster) CheckVersion(release Release) error {
	for _, step := range Steps() {
		installed, _, _, err := c.Installed(step.Release)
		if err != nil {
			return err
		}
		if installed == "" || installed == release.Version {
			continue
		}
		if older(release.Version, installed) {
			return fmt.Errorf(
				"cannot install Loco %s over %s of the later Loco %s", release.Version, step.Release, installed)
		}
		if step.prerequisite() {
			continue
		}
		finished, err := c.finished(step)
		if err != nil {
			return err
		}
		if finished {
			return fmt.Errorf(
				"%s is installed at Loco %s, not %s; run locoadm upgrade",
				step.Release,
				installed,
				release.Version,
			)
		}
	}
	return nil
}

// CheckSecrets names the Secrets on the cluster that differ from the directory's. Until a Loco chart has finished
// installing, ApplyObjects may correct them; after that only an upgrade may.
func (c *Cluster) CheckSecrets(ctx context.Context, directory Directory) ([]string, error) {
	changed, err := c.ChangedSecrets(ctx, directory)
	if err != nil || len(changed) == 0 {
		return nil, err
	}
	for _, step := range Steps() {
		if step.prerequisite() {
			continue
		}
		finished, finishedErr := c.finished(step)
		if finishedErr != nil {
			return nil, finishedErr
		}
		if finished {
			return nil, fmt.Errorf(
				"these Secrets on the cluster differ from the directory's: %s; run locoadm upgrade to apply the change",
				strings.Join(changed, ", "),
			)
		}
	}
	return changed, nil
}

// older compares published versions; builds of a commit have no order.
func older(version, installed string) bool {
	version, installed = "v"+version, "v"+installed
	if modsemver.Prerelease(version)+modsemver.Prerelease(installed) != "" {
		return false
	}
	return modsemver.Compare(version, installed) < 0
}

// finished reports whether any revision of a release was deployed.
func (c *Cluster) finished(step Step) (bool, error) {
	revisions, err := c.finishedRevisions(step)
	return len(revisions) > 0, err
}

// finishedRevisions returns the recorded revisions of a release that were deployed.
func (c *Cluster) finishedRevisions(step Step) ([]*helmrelease.Release, error) {
	configuration, err := c.helm(step.Namespace)
	if err != nil {
		return nil, err
	}
	revisions, err := configuration.Releases.History(step.Release)
	if errors.Is(err, driver.ErrReleaseNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the history of Helm release %s: %w", step.Release, err)
	}
	var finished []*helmrelease.Release
	for _, revision := range revisions {
		record, ok := revision.(*helmrelease.Release)
		if !ok {
			return nil, fmt.Errorf("read Helm release %s: unexpected record %T", step.Release, revision)
		}
		if status := record.Info.Status; status == helmcommon.StatusDeployed ||
			status == helmcommon.StatusSuperseded {
			finished = append(finished, record)
		}
	}
	return finished, nil
}

// Check runs every check an installation and an upgrade share, and changes nothing.
func (c *Cluster) Check(ctx context.Context, directory Directory, release Release) error {
	if err := c.checkFlux(ctx); err != nil {
		return err
	}
	if err := c.CheckDirectories(ctx, map[string]Directory{".": directory}, release); err != nil {
		return err
	}
	releases := map[string]helmRelease{}
	for _, step := range Steps() {
		if !step.Enabled(directory) {
			continue
		}
		configuration, err := c.helm(step.Namespace)
		if err != nil {
			return err
		}
		record, _, err := lastRevision(configuration, step.Release)
		if err != nil {
			return err
		}
		releases[step.Release] = helmRelease{configuration, record}
	}
	return c.checkCluster(ctx, directory, release, releases)
}

// CheckManaged runs the checks of Check that read the cluster, for a cluster on which Flux or Argo CD installs Loco
// instead of locoadm, and changes nothing. It leaves out the settings checks and Helm's records of releases: Flux's
// lack locoadm's label, which Check refuses, and Argo CD writes none.
func (c *Cluster) CheckManaged(ctx context.Context, directory Directory, release Release) error {
	return c.checkCluster(ctx, directory, release, nil)
}

// helmRelease is locoadm's view of a chart's Helm release. Its zero value stands for a cluster on which Flux or
// Argo CD installs Loco.
type helmRelease struct {
	// configuration reads and writes the release's records; nil when locoadm does not install the chart.
	configuration *action.Configuration
	// record is the release's newest revision; nil without one.
	record *helmrelease.Release
}

// managed reports whether Flux or Argo CD installs the chart.
func (r helmRelease) managed() bool { return r.configuration == nil }

// checkCluster checks that the cluster can take the directory's charts, each with its Helm release.
func (c *Cluster) checkCluster(
	ctx context.Context, directory Directory, release Release, releases map[string]helmRelease,
) error {
	for _, step := range Steps() {
		if !step.Enabled(directory) {
			continue
		}
		if err := c.checkStep(ctx, step, directory, release, releases[step.Release]); err != nil {
			return err
		}
	}
	return c.checkCRDs(ctx, release)
}

// checkCRDs downloads the release's Gateway API and Envoy Gateway CRDs, and fails when applying them would downgrade
// the cluster's.
func (c *Cluster) checkCRDs(ctx context.Context, release Release) error {
	crds, err := c.gatewayCRDs(ctx, release)
	if err != nil {
		return err
	}
	for _, crd := range crds {
		current, getErr := c.dynamic.Resource(crdResource).Get(ctx, crd.GetName(), metav1.GetOptions{})
		if apierrors.IsNotFound(getErr) {
			continue
		}
		if getErr != nil {
			return fmt.Errorf("read CRD %s: %w", crd.GetName(), getErr)
		}
		if err = checkGatewayCRD(current, crd); err != nil {
			return err
		}
	}
	return nil
}

func checkGatewayCRD(current, want *unstructured.Unstructured) error {
	have, need := current.GetAnnotations(), want.GetAnnotations()
	if have[gatewayVersion] == "" || appliedByLocoadm(current) {
		return nil
	}
	newer := modsemver.Compare(have[gatewayVersion], need[gatewayVersion]) > 0
	otherChannel := have[gatewayChannel] == "experimental" && need[gatewayChannel] != "experimental"
	if newer || otherChannel {
		return fmt.Errorf(
			"the cluster's CRD %s is from Gateway API %s (%s channel), and Loco would replace it with %s (%s channel)",
			current.GetName(),
			have[gatewayVersion],
			have[gatewayChannel],
			need[gatewayVersion],
			need[gatewayChannel],
		)
	}
	return nil
}

// appliedByLocoadm reports whether locoadm set a CRD's current Gateway API version and channel.
func appliedByLocoadm(crd *unstructured.Unstructured) bool {
	return slices.ContainsFunc(crd.GetManagedFields(), func(entry metav1.ManagedFieldsEntry) bool {
		if entry.Manager != fieldManager || entry.FieldsV1 == nil {
			return false
		}
		fields := entry.FieldsV1.GetRawString()
		return strings.Contains(fields, `"f:`+gatewayVersion+`"`) && strings.Contains(fields, `"f:`+gatewayChannel+`"`)
	})
}

// checkFlux fails when a Flux HelmRelease owns a Loco chart, which would undo what locoadm installs.
func (c *Cluster) checkFlux(ctx context.Context) error {
	releases, err := c.dynamic.Resource(helmReleaseResource).List(ctx, metav1.ListOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("list Flux HelmReleases: %w", err)
	}
	for _, item := range releases.Items {
		releaseName, _, nameErr := unstructured.NestedString(item.Object, "spec", "releaseName")
		if nameErr != nil {
			return fmt.Errorf("read Flux HelmRelease %s/%s: %w", item.GetNamespace(), item.GetName(), nameErr)
		}
		if loco := []string{ControlPlane, Worker}; slices.Contains(loco, item.GetName()) ||
			slices.Contains(loco, releaseName) {
			return fmt.Errorf(
				"flux HelmRelease %s/%s manages Loco on this cluster; change it in its Git repository",
				item.GetNamespace(),
				item.GetName(),
			)
		}
	}
	return nil
}

func (c *Cluster) checkStep(
	ctx context.Context, step Step, directory Directory, release Release, installed helmRelease,
) error {
	external, err := c.external(ctx, step, installed.record, release)
	if err != nil {
		return err
	}
	if external {
		return c.checkSolverSecrets(ctx, step, directory)
	}
	if installed.record != nil {
		if err = checkPending(installed.record); err != nil {
			return err
		}
	}
	values := directory.Values[step.Release]
	// locoadm installs a prerequisite it has no release of; the server checks that none of its objects exist.
	installsPrerequisite := !installed.managed() && installed.record == nil && step.prerequisite()
	var manifest string
	if installsPrerequisite {
		manifest, err = c.renderWith(ctx, installed.configuration, action.DryRunServer, step, values, release)
	} else {
		manifest, err = c.render(ctx, step, values, release)
	}
	if err != nil {
		return err
	}
	objects, err := decodeObjects([]byte(manifest))
	if err != nil {
		return fmt.Errorf("read the objects of %s: %w", step.Release, err)
	}
	if err = c.checkAPIServices(ctx, step, objects, installed); err != nil {
		return err
	}
	return c.checkKubelets(ctx, step, objects)
}

// checkAPIServices fails when the cluster serves an API that a chart's manifest also registers, such as
// metrics.k8s.io, through an APIService the chart does not own. Argo CD leaves out Helm's ownership annotations, so
// under Flux or Argo CD an APIService that sends requests to the chart's Service is the chart's.
func (c *Cluster) checkAPIServices(
	ctx context.Context, step Step, objects []*unstructured.Unstructured, installed helmRelease,
) error {
	for _, object := range objects {
		if object.GetKind() != "APIService" {
			continue
		}
		current, getErr := c.dynamic.Resource(apiServiceResource).Get(ctx, object.GetName(), metav1.GetOptions{})
		if apierrors.IsNotFound(getErr) {
			continue
		}
		if getErr != nil {
			return fmt.Errorf("read APIService %s: %w", object.GetName(), getErr)
		}
		owner := current.GetAnnotations()
		ownedByHelm := owner["meta.helm.sh/release-name"] == step.Release &&
			owner["meta.helm.sh/release-namespace"] == step.Namespace
		chartOwns := ownedByHelm || (installed.managed() && sameService(current, object))
		if chartOwns {
			continue
		}
		return fmt.Errorf(
			"the cluster already has APIService %s, which %s did not install; set metrics-server.enabled: false in "+
				"%s.yaml to use it, or delete it if nothing serves it",
			object.GetName(),
			step.Release,
			step.Release,
		)
	}
	return nil
}

// sameService reports whether two APIServices send requests to the same Service.
func sameService(current, want *unstructured.Unstructured) bool {
	name, namespace := setting(current.Object, "spec.service.name"), setting(current.Object, "spec.service.namespace")
	return name != "" && name == setting(want.Object, "spec.service.name") &&
		namespace == setting(want.Object, "spec.service.namespace")
}

// checkSolverSecrets fails when a cert-manager in another namespace would look there for a Secret that a solver
// names, because the directory's solver Secrets go to the cert-manager namespace.
func (c *Cluster) checkSolverSecrets(ctx context.Context, step Step, directory Directory) error {
	if step.Release != platformrelease.CertManager {
		return nil
	}
	deployments, err := c.deployments(ctx, step.Release)
	if err != nil {
		return err
	}
	elsewhere := slices.IndexFunc(deployments, func(deployment appsv1.Deployment) bool {
		return deployment.Namespace != step.Namespace
	})
	if elsewhere < 0 {
		return nil
	}
	for _, release := range []string{ControlPlane, Worker} {
		solvers, pathErr := common.Values(directory.Values[release]).PathValue(solversPath)
		if pathErr == nil && solverSecrets(solvers) {
			return fmt.Errorf(
				"%s: a solver in %s names a Secret, which the cluster's cert-manager reads from its own namespace %s, not %s",
				release,
				solversPath,
				deployments[elsewhere].Namespace,
				step.Namespace,
			)
		}
	}
	return nil
}

// deployments lists the Deployments of a chart in every namespace.
func (c *Cluster) deployments(ctx context.Context, chartName string) ([]appsv1.Deployment, error) {
	list, err := c.client.AppsV1().Deployments("").
		List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=" + chartName})
	if err != nil {
		return nil, fmt.Errorf("list %s Deployments: %w", chartName, err)
	}
	return list.Items, nil
}

// external reports whether the cluster runs the chart's software without locoadm. It fails when Loco cannot use
// it, and when a Helm release locoadm did not install has the chart's name. The record is nil without one.
func (c *Cluster) external(
	ctx context.Context,
	step Step,
	record *helmrelease.Release,
	release Release,
) (bool, error) {
	if record != nil && record.Labels[versionLabel] != "" {
		return false, nil
	}
	if step.prerequisite() {
		if existing, err := c.existing(ctx, step, release); err != nil || existing {
			return existing, err
		}
	}
	if record != nil {
		return false, fmt.Errorf(
			"locoadm did not install Helm release %s in namespace %s, and cannot replace it",
			step.Release,
			step.Namespace,
		)
	}
	return false, nil
}

// checkPending fails while the operation Helm recorded may still be running. Every operation ends within
// chartTimeout, so an older one was killed.
func checkPending(record *helmrelease.Release) error {
	started := record.Info.LastDeployed
	if !record.Info.Status.IsPending() || time.Since(started) >= chartTimeout {
		return nil
	}
	return fmt.Errorf(
		"an operation on %s that started at %s may still be running; if it was killed, run this again after %s",
		record.Name,
		started.Local().Format(time.TimeOnly),
		started.Add(chartTimeout).Local().Format(time.TimeOnly),
	)
}

// existing reports whether the cluster runs a prerequisite locoadm did not install, and fails when Loco
// cannot use it.
func (c *Cluster) existing(ctx context.Context, step Step, release Release) (bool, error) {
	content, err := c.chart(ctx, step, release)
	if err != nil {
		return false, err
	}
	deployments, err := c.deployments(ctx, content.Name())
	if err != nil {
		return false, err
	}
	for _, deployment := range deployments {
		version := deployment.Labels["app.kubernetes.io/version"]
		if err = supported(step.Release, version, content.AppVersion()); err == nil &&
			step.Release == platformrelease.EnvoyGateway {
			err = c.checkGatewayMode(ctx, deployment, content, step.Values())
		}
		if err == nil && deployment.Status.AvailableReplicas == 0 {
			err = errors.New("it has no available replicas")
		}
		if err != nil {
			return false, fmt.Errorf(
				"%s %s in namespace %s was not installed by locoadm and Loco cannot use it: %w",
				step.Release,
				version,
				deployment.Namespace,
				err,
			)
		}
	}
	return len(deployments) > 0, nil
}

// supported checks the version of a prerequisite locoadm did not install against the one it would install.
// cert-manager supports a minor version until the second one after it: https://cert-manager.io/docs/releases/.
func supported(release, version, pinned string) error {
	if release != platformrelease.CertManager {
		if strings.TrimPrefix(version, "v") != strings.TrimPrefix(pinned, "v") {
			return fmt.Errorf("its version is not %s", pinned)
		}
		return nil
	}
	want, err := semver.NewVersion(pinned)
	if err != nil {
		return fmt.Errorf("read pinned version %s: %w", pinned, err)
	}
	oldest := semver.New(want.Major(), want.Minor()-min(want.Minor(), 1), 0, "", "")
	have, err := semver.NewVersion(version)
	if err != nil {
		return fmt.Errorf("its version label %q is not a version", version)
	}
	if have.LessThan(oldest) || have.Major() != want.Major() {
		return fmt.Errorf("it is older than v%s or not a v%d release", oldest, want.Major())
	}
	return nil
}

// checkGatewayMode compares the settings Loco's Gateways depend on with a running Envoy Gateway's.
func (c *Cluster) checkGatewayMode(
	ctx context.Context,
	deployment appsv1.Deployment,
	content *chart.Chart,
	values map[string]any,
) error {
	config, err := c.client.CoreV1().ConfigMaps(deployment.Namespace).
		Get(ctx, "envoy-gateway-config", metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read its configuration: %w", err)
	}
	var have common.Values
	if err = yaml.Unmarshal([]byte(config.Data["envoy-gateway.yaml"]), &have); err != nil {
		return fmt.Errorf("read its configuration: %w", err)
	}
	want, err := chartutil.CoalesceValues(content, values)
	if err != nil {
		return err
	}
	for _, setting := range []string{
		"gateway.controllerName", "provider.type", "provider.kubernetes.deploy.type", "extensionApis.enableBackend",
	} {
		expected, wantErr := want.PathValue("config.envoyGateway." + setting)
		if wantErr != nil {
			return wantErr
		}
		if actual, haveErr := have.PathValue(setting); haveErr != nil || actual != expected {
			return fmt.Errorf("its %s is not %v", setting, expected)
		}
	}
	if _, err = have.Table("provider.kubernetes.watch"); err == nil {
		return errors.New("its provider.kubernetes.watch is set, so it does not watch every namespace")
	}
	return nil
}
