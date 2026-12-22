package install

const (
	ControlPlane = "loco-control-plane"
	Worker       = "loco-worker"
)

// Step is one Helm release of an installation.
type Step struct {
	Release, Namespace string
	// Artifact is the chart's key in Release.Artifacts.
	Artifact string
	// Values merges the values the release pins over the operator's.
	Values func(user map[string]any, r Release) map[string]any
	// Enabled reports whether the directory installs this chart.
	Enabled func(d Directory) bool
}

// Steps lists every chart in the order install and upgrade apply them.
func Steps() []Step {
	return nil
}
