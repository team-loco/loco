package install

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	helmrelease "helm.sh/helm/v4/pkg/release/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/team-loco/loco/cmd/internal/host"
	"github.com/team-loco/loco/cmd/internal/skew"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
)

// AllowUnknownVersionFlag lets an upgrade continue when two versions have no order.
const AllowUnknownVersionFlag = "allow-unknown-version"

// ControlPlaneURL is the API address a worker's values name.
func ControlPlaneURL(worker map[string]any) (string, error) {
	api, _, err := unstructured.NestedString(worker, "env", "CONTROL_PLANE_URL")
	if err != nil {
		return "", err
	}
	if _, err = host.ParseURL("env.CONTROL_PLANE_URL in loco-worker.yaml", api); err != nil {
		return "", err
	}
	return strings.TrimRight(api, "/"), nil
}

// Versions decides whether an upgrade to Target is allowed.
type Versions struct {
	Target string
	// AllowUnknown accepts versions that cannot be compared, such as development builds.
	AllowUnknown bool
}

// CheckInstalled refuses to downgrade release from the installed version. undo is the command that returns it to an
// older version, if there is one.
func (v Versions) CheckInstalled(release, installed, undo string) error {
	switch skew.Between(v.Target, installed) {
	case skew.Ahead:
		refusal := fmt.Sprintf("cannot downgrade %s from %s to %s", release, installed, v.Target)
		if undo == "" {
			return errors.New(refusal)
		}
		return fmt.Errorf("%s. To return this chart to the version before it, run\n%s\n"+
			"Database migrations stay applied; each release keeps them compatible with the release before it",
			refusal, undo)
	case skew.Unknown:
		return v.unknown(release, installed)
	default:
		return nil
	}
}

// NeedsWorkers reports whether upgrading a control plane from installed can leave a worker too far behind.
func (v Versions) NeedsWorkers(installed string) bool {
	return installed != v.Target && !skew.SameMinor(installed, v.Target)
}

// CheckWorkers refuses upgrading a control plane from installed when that leaves a worker more than one
// minor version behind.
func (v Versions) CheckWorkers(installed string, workers []*clusterv1.Cluster) error {
	var refused, behind []string
	var unknown error
	for _, worker := range workers {
		version := worker.GetAgentVersion()
		if worker.GetRemovedAt() != nil || version == "" {
			continue
		}
		switch skew.Between(v.Target, version) {
		case skew.Unsupported:
			refused = append(refused, worker.GetName())
			if skew.SameMinor(installed, version) || skew.Between(installed, version) == skew.Ahead {
				continue
			}
			behind = append(behind, fmt.Sprintf(
				"%s runs %s: upgrade it with locoadm %s first. If it is gone, run locoadm cluster pause %[4]s and "+
					"locoadm cluster remove %[4]s, with --force if it still has workloads",
				worker.GetName(), version, installed, worker.GetId()))
		case skew.Unknown:
			unknown = errors.Join(unknown, v.unknown("worker "+worker.GetName(), version))
		case skew.Supported, skew.Ahead:
		}
	}
	switch {
	case len(refused) == 0:
		return unknown
	case skew.NewMajor(installed, v.Target):
		return fmt.Errorf("cannot upgrade the control plane from %s to %s: "+
			"a new major version is not supported while workers are registered: %s",
			installed, v.Target, strings.Join(refused, ", "))
	case len(behind) > 0:
		return fmt.Errorf("a control plane on %s supports workers at most one minor version behind it\n%s",
			v.Target, strings.Join(behind, "\n"))
	default:
		return fmt.Errorf("a control plane on %s supports workers at most one minor version behind it: "+
			"upgrade the control plane and then its workers to Loco %s first", v.Target, skew.NextMinor(installed))
	}
}

// CheckControlPlane refuses upgrading a worker from installed to a version its control plane, at version api, does
// not support.
func (v Versions) CheckControlPlane(api, installed string) error {
	switch skew.Between(api, v.Target) {
	case skew.Ahead:
		return fmt.Errorf("the control plane runs %s, and a worker cannot run ahead of it at %s: %s",
			api, v.Target, v.before(api, installed))
	case skew.Unsupported:
		return fmt.Errorf("the control plane runs %s, and a worker at %s is more than one minor version behind it: "+
			"use locoadm %s", api, v.Target, api)
	case skew.Unknown:
		return v.unknown("the control plane", api)
	default:
		return nil
	}
}

// before names what comes before upgrading a worker from installed to a target its control plane, at version api, has
// not reached.
func (v Versions) before(api, installed string) string {
	switch {
	case skew.NewMajor(api, v.Target):
		return "a new major version is not supported while workers are registered"
	case skew.Between(api, installed) == skew.Ahead:
		return "upgrade the control plane first"
	case !skew.SameMinor(api, installed):
		return "upgrade this worker with locoadm " + api + " first"
	case skew.Between(v.Target, api) == skew.Unsupported:
		return "upgrade the control plane and then this worker to Loco " + skew.NextMinor(api) + " first"
	default:
		return "upgrade the control plane first"
	}
}

func (v Versions) unknown(subject, version string) error {
	if v.AllowUnknown {
		return nil
	}
	return fmt.Errorf("cannot compare %q, the version of %s, with %s; pass --%s to upgrade anyway",
		version, subject, v.Target, AllowUnknownVersionFlag)
}

// Installation is what Helm's records say locoadm installed on a cluster.
type Installation struct {
	// Values holds the operator's values of each chart locoadm installed, keyed by release name.
	Values map[string]map[string]any
	// Versions holds the Loco version of each installed Loco release.
	Versions map[string]string
	// Undo holds the command that returns a Loco release to its last older version, if Helm still has one.
	Undo map[string]string
}

// Installation reads the Loco releases on the cluster. It fails when there are none, and when
// Flux installs them: their Helm records are Flux's.
func (c *Cluster) Installation(ctx context.Context) (Installation, error) {
	if err := c.checkFlux(ctx); err != nil {
		return Installation{}, err
	}
	found := Installation{
		Values: map[string]map[string]any{}, Versions: map[string]string{}, Undo: map[string]string{},
	}
	for _, step := range Steps() {
		release := step.Release
		version, values, ok, err := c.Installed(release)
		if err != nil {
			return Installation{}, err
		}
		if !ok {
			continue
		}
		// Helm reads empty values back as nil, which means a chart is not installed.
		if values == nil {
			values = map[string]any{}
		}
		if step.prerequisite() {
			if version != "" {
				found.Values[release] = values
			}
			continue
		}
		if version == "" {
			return Installation{}, fmt.Errorf("%s on %s was not installed by locoadm", release, c.context)
		}
		revisions, err := c.finishedRevisions(step)
		if err != nil {
			return Installation{}, err
		}
		if release == ControlPlane && len(revisions) == 0 {
			return Installation{}, fmt.Errorf("%s on %s never finished installing; "+
				"run locoadm install <dir> --kube-context %[2]s to finish it", release, c.context)
		}
		found.Values[release], found.Versions[release] = values, version
		found.Undo[release] = c.undo(step, version, revisions)
	}
	if len(found.Versions) == 0 {
		return Installation{}, fmt.Errorf("no Loco installation on %s; run locoadm install", c.context)
	}
	return found, nil
}

// undo returns the command that rolls a release back to its newest revision older than version, or "" without one.
func (c *Cluster) undo(step Step, version string, revisions []*helmrelease.Release) string {
	revision := 0
	for _, record := range revisions {
		if older(record.Labels[versionLabel], version) {
			revision = max(revision, record.Version)
		}
	}
	if revision == 0 {
		return ""
	}
	return fmt.Sprintf("helm rollback %s %d --namespace %s --kube-context %s",
		step.Release, revision, step.Namespace, c.context)
}

// With returns the installation with the settings in the directory at path replacing the installed ones. A chart
// without a values file there keeps its installed settings. The values of a Loco chart that is not installed are left
// out, and missing names it.
func (i Installation) With(path string) (directory Directory, missing []string, err error) {
	if directory, err = ReadDirectory(path); err != nil {
		return Directory{}, nil, err
	}
	for _, release := range []string{ControlPlane, Worker} {
		if directory.Values[release] != nil && i.Versions[release] == "" {
			delete(directory.Values, release)
			missing = append(missing, release)
		}
	}
	values := maps.Clone(i.Values)
	maps.Copy(values, directory.Values)
	directory.Values = values
	return directory, missing, nil
}
