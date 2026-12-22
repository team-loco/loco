package enroll

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
)

// localRegion is the development region, which the API creates on demand.
const localRegion = "local-1"

var regionCode = regexp.MustCompile(`^(([a-z0-9]+)-([a-z0-9]+))-([0-9]+)$`)

// CheckFirstRegion fails unless an API without any region would create the target's region for its first cluster.
func CheckFirstRegion(target Target) error {
	_, err := newRegion(target, nil)
	return err
}

// newRegion returns the country and subdivision from which the API builds the target's region, or nil when
// the API takes the region by its code. known are the registered codes. It fails when the API would build another
// code: it numbers a region one above the highest registered for the country and subdivision.
func newRegion(target Target, known []string) (*clusterv1.NewRegion, error) {
	region := target.Region
	if region == localRegion || slices.Contains(known, region) {
		return nil, nil
	}
	parts := regionCode.FindStringSubmatch(region)
	if parts == nil {
		return nil, fmt.Errorf(
			"region %q is not a country, a state or province and a number, such as us-ca-1; set %s to such a code",
			region, target.RegionSettings,
		)
	}
	highest := 0
	for _, code := range known {
		registered := regionCode.FindStringSubmatch(code)
		if !strings.HasPrefix(code, parts[1]+"-") || registered == nil {
			continue
		}
		number, err := strconv.Atoi(registered[4])
		if err != nil {
			return nil, fmt.Errorf("read the number of region %s: %w", code, err)
		}
		highest = max(highest, number)
	}
	if next := fmt.Sprintf("%s-%d", parts[1], highest+1); next != region {
		return nil, fmt.Errorf(
			"region %s is not registered, and the API would number a new region there %s; set %s to %[2]s, "+
				"or to a region that locoadm region list prints", region, next, target.RegionSettings,
		)
	}
	return &clusterv1.NewRegion{Country: parts[2], Subdivision: parts[3]}, nil
}
