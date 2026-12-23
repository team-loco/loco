package install

import "github.com/team-loco/loco/internal/platformrelease"

const (
	ControlPlane = platformrelease.ControlPlane
	Worker       = platformrelease.Worker
)

// Step installs or upgrades one chart.
type Step struct{ platformrelease.Chart }

// Steps lists every chart in the order install and upgrade apply them.
func Steps() []Step {
	steps := make([]Step, 0, len(platformrelease.Charts))
	for _, chart := range platformrelease.Charts {
		steps = append(steps, Step{chart})
	}
	return steps
}

// Values are the settings Loco fixes on the chart, such as image pins. An operator's never override them.
func (s Step) Values(r Release) map[string]any {
	return s.Chart.Values(r.Version, r.Commit, r.Images)
}

// Enabled reports whether the directory installs this chart.
func (s Step) Enabled(d Directory) bool {
	switch s.Release {
	case ControlPlane, Worker:
		return d.Values[s.Release] != nil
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
