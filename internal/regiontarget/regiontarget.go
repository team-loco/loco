// Package regiontarget reads the per-region targets of a resource spec.
package regiontarget

import (
	"slices"

	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

// Enabled returns the sorted names of the enabled regions.
func Enabled(regions map[string]*resourcev1.RegionTarget) []string {
	enabled := make([]string, 0, len(regions))
	for region, target := range regions {
		if target.GetEnabled() {
			enabled = append(enabled, region)
		}
	}
	slices.Sort(enabled)
	return enabled
}
