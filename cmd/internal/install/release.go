package install

import "context"

// Release is a published Loco version: release.json's digest-pinned charts, CRDs and images.
type Release struct {
	Version   string            `json:"version"`
	Commit    string            `json:"coreCommit"`
	Artifacts map[string]string `json:"artifacts"`
	Images    map[string]string `json:"images"`
}

// LoadRelease reads release.json from file or, when file is empty, from the published platform bundle of version.
func LoadRelease(_ context.Context, _, _ string) (Release, error) {
	return Release{}, errNotImplemented
}
