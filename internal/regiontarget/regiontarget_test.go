package regiontarget

import (
	"slices"
	"testing"

	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
)

func TestEnabledSortsTheEnabledRegions(t *testing.T) {
	regions := map[string]*resourcev1.RegionTarget{
		"us-west": {Enabled: true},
		"eu-west": {Enabled: false},
		"us-east": {Enabled: true},
		"ap-east": nil,
	}
	if got := Enabled(regions); !slices.Equal(got, []string{"us-east", "us-west"}) {
		t.Errorf("Enabled = %v, want [us-east us-west]", got)
	}
}
