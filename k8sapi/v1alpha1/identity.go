package v1alpha1

import "strconv"

const (
	KeyPlacementID       = "loco.io/placement-id"
	KeyPlacementRevision = "loco.io/placement-revision"
)

// PlacementPayload is the desired application the API stores on a placement and the agent applies.
// +kubebuilder:object:generate=false
type PlacementPayload struct {
	AppSpec *PlacementSpec `json:"app_spec"`
}

// EnvSecretName is the name of the Secret in the environment namespace that holds a placement's secret values.
func EnvSecretName(resourceID string) string {
	return PlacementName(resourceID) + "-env"
}

// EnvSecretRevision reads the placement revision label of a env Secret.
func EnvSecretRevision(labels map[string]string) (int64, bool) {
	return revisionOf(labels, KeyPlacementRevision)
}

func (a *Placement) PlacementID() string {
	return a.Spec.PlacementID
}

func (a *Placement) PlacementRevision() (int64, bool) {
	return revisionOf(a.GetAnnotations(), KeyPlacementRevision)
}

// Placement reads the control-plane ID and revision; ok is false unless both are present.
func (a *Placement) Placement() (id string, revision int64, ok bool) {
	id = a.PlacementID()
	if id == "" {
		return "", 0, false
	}
	revision, ok = a.PlacementRevision()
	if !ok {
		return "", 0, false
	}
	return id, revision, true
}

func revisionOf(values map[string]string, key string) (int64, bool) {
	value, ok := values[key]
	if !ok {
		return 0, false
	}
	revision, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, false
	}
	return revision, true
}

// PlacementEnvSecretName keeps each cron revision's values available to unfinished runs.
func PlacementEnvSecretName(spec *PlacementSpec, revision int64) string {
	name := EnvSecretName(spec.ResourceID)
	if spec.Type == ResourceTypeCron {
		return name + "-r" + strconv.FormatInt(revision, 10)
	}
	return name
}
