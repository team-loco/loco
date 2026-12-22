package install

import "github.com/team-loco/loco/internal/platformrelease"

const (
	ControlPlane = platformrelease.ControlPlane
	Worker       = platformrelease.Worker
)

// Step is one Helm release of an installation.
type Step struct {
	Release, Namespace string
	// Artifact is the chart's key in Release.Artifacts.
	Artifact string
	// Values are the settings Loco fixes on the chart, such as image pins. An operator's never override them.
	Values func(r Release) map[string]any
	// Enabled reports whether the directory installs this chart.
	Enabled func(d Directory) bool

	appliesCRDs bool
}

// Steps lists every chart in the order install and upgrade apply them.
func Steps() []Step {
	steps := make([]Step, 0, len(platformrelease.Charts))
	for _, chart := range platformrelease.Charts {
		steps = append(steps, Step{
			Release:     chart.Release,
			Namespace:   chart.Namespace,
			Artifact:    chart.Artifact,
			Values:      func(r Release) map[string]any { return chart.Values(r.Commit, r.Images) },
			Enabled:     func(d Directory) bool { return enabled(chart.Release, d) },
			appliesCRDs: chart.AppliesCRDs,
		})
	}
	return steps
}

func enabled(release string, d Directory) bool {
	switch release {
	case ControlPlane, Worker:
		return d.Values[release] != nil
	case platformrelease.CloudNativePG:
		postgres, ok := d.Values[ControlPlane]["postgres"].(map[string]any)
		return ok && postgres["enabled"] == true
	default:
		return true
	}
}

// prerequisite reports whether the chart is third-party software a cluster may already run.
func (s Step) prerequisite() bool {
	return s.Release != ControlPlane && s.Release != Worker
}
