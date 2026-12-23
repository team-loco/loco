package install

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/team-loco/loco/cmd/internal/host"
	"github.com/team-loco/loco/cmd/internal/skew"
	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	"github.com/team-loco/loco/internal/platformrelease"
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

// CheckInstalled refuses to downgrade release from the installed version.
func (v Versions) CheckInstalled(release, installed string) error {
	switch skew.Between(v.Target, installed) {
	case skew.Ahead:
		return fmt.Errorf("cannot downgrade %s from %s to %s. "+
			"To undo the last upgrade of this chart, run: helm rollback %s --namespace %s\n"+
			"Database migrations stay applied; each release keeps them compatible with the release before it",
			release, installed, v.Target, release, platformrelease.Namespace)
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

// CheckWorkers refuses a control-plane upgrade that leaves a worker more than one minor version behind.
func (v Versions) CheckWorkers(workers []*clusterv1.Cluster) error {
	var behind []string
	var unknown error
	for _, worker := range workers {
		version := worker.GetAgentVersion()
		if worker.GetRemovedAt() != nil || version == "" {
			continue
		}
		switch skew.Between(v.Target, version) {
		case skew.Unsupported:
			behind = append(behind, fmt.Sprintf(
				"%s runs %s: upgrade it first or, if it is gone, run locoadm cluster remove %s",
				worker.GetName(), version, worker.GetId()))
		case skew.Unknown:
			unknown = errors.Join(unknown, v.unknown("worker "+worker.GetName(), version))
		case skew.Supported, skew.Ahead:
		}
	}
	if len(behind) > 0 {
		return fmt.Errorf("a control plane on %s supports workers at most one minor version behind it\n%s",
			v.Target, strings.Join(behind, "\n"))
	}
	return unknown
}

// CheckControlPlane refuses a worker version its control plane, at version api, does not support.
func (v Versions) CheckControlPlane(api string) error {
	switch skew.Between(api, v.Target) {
	case skew.Ahead:
		return fmt.Errorf("the control plane runs %s, and a worker cannot run ahead of it at %s: "+
			"upgrade the control plane first", api, v.Target)
	case skew.Unsupported:
		return fmt.Errorf("the control plane runs %s, and a worker at %s is more than one minor version behind it: "+
			"use locoadm %s", api, v.Target, api)
	case skew.Unknown:
		return v.unknown("the control plane", api)
	default:
		return nil
	}
}

func (v Versions) unknown(subject, version string) error {
	if v.AllowUnknown {
		return nil
	}
	return fmt.Errorf("cannot compare %q, the version of %s, with %s; to upgrade anyway, pass --%s",
		version, subject, v.Target, AllowUnknownVersionFlag)
}

// Installation is what Helm's records say locoadm installed on a cluster.
type Installation struct {
	// Values holds the operator's values of each chart locoadm installed, keyed by release name.
	Values map[string]map[string]any
	// Versions holds the Loco version of each installed Loco release.
	Versions map[string]string
}

// Installation reads the Loco releases on the cluster. It fails when there are none, and when
// Flux installs them: their Helm records are Flux's.
func (c *Cluster) Installation(ctx context.Context) (Installation, error) {
	if err := c.checkFlux(ctx); err != nil {
		return Installation{}, err
	}
	found := Installation{Values: map[string]map[string]any{}, Versions: map[string]string{}}
	for _, step := range Steps() {
		release := step.Release
		version, values, ok, err := c.Installed(release)
		if err != nil {
			return Installation{}, err
		}
		if !ok {
			continue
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
		found.Values[release], found.Versions[release] = values, version
	}
	if len(found.Versions) == 0 {
		return Installation{}, fmt.Errorf("no Loco installation on %s; run locoadm install", c.context)
	}
	return found, nil
}

// With returns the installation with the settings in the directory at path replacing the installed ones. A chart
// without a values file there keeps its installed settings.
func (i Installation) With(path string) (Directory, error) {
	directory, err := ReadDirectory(path)
	if err != nil {
		return Directory{}, err
	}
	for _, release := range []string{ControlPlane, Worker} {
		if directory.Values[release] != nil && i.Versions[release] == "" {
			return Directory{}, fmt.Errorf(
				"%s holds values for %s, which is not installed; run locoadm install",
				path,
				release,
			)
		}
	}
	values := maps.Clone(i.Values)
	maps.Copy(values, directory.Values)
	directory.Values = values
	return directory, nil
}
