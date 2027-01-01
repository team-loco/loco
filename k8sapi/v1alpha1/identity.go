package v1alpha1

import "strconv"

const (
	KeyPlacementID       = "loco.io/placement-id"
	KeyPlacementRevision = "loco.io/placement-revision"
	// KeyDeletedRevision is the revision at which the API deleted a volume for good. The agent sets it before it
	// deletes the Placement.
	KeyDeletedRevision = "loco.io/deleted-revision"
)

// PlacementPayload is the desired application the API stores on a placement and the agent applies.
// +kubebuilder:object:generate=false
type PlacementPayload struct {
	AppSpec *PlacementSpec `json:"app_spec"`
}

// EnvSecretRevision reads the placement revision label of an env Secret.
func EnvSecretRevision(labels map[string]string) (int64, bool) {
	return revisionOf(labels, KeyPlacementRevision)
}

func (a *Placement) PlacementID() string {
	return a.Spec.PlacementID
}

func (a *Placement) PlacementRevision() (int64, bool) {
	return revisionOf(a.GetAnnotations(), KeyPlacementRevision)
}

// DeletedForGood is whether the API deleted this volume and has not asked for it again since.
func (a *Placement) DeletedForGood() bool {
	deleted, marked := revisionOf(a.GetAnnotations(), KeyDeletedRevision)
	wanted, placed := a.PlacementRevision()
	return marked && placed && deleted >= wanted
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

// PlacementEnvSecretName keeps each revision's values available to its workloads.
func PlacementEnvSecretName(spec *PlacementSpec, revision int64) string {
	return PlacementName(spec.ResourceID) + "-env-r" + strconv.FormatInt(revision, 10)
}

// StagedEnvSecretName addresses the agent's copy of a placement's current values.
func StagedEnvSecretName(placementID string) string { return "env-" + placementID }
