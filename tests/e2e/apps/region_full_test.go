package apps

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	resourcev1 "github.com/team-loco/loco/gen/go/loco/resource/v1"
	"github.com/team-loco/loco/tests/e2e/platform"
)

const fillerNamespace = "e2e-region-full"

// TestARegionIsFullWhileItsNodesHaveNoRoom takes the shard's region from available to full and
// back through the real agent: a pod outside Loco's namespaces on each node takes all but 50m of
// its free CPU, below the smallest 100m replica, and ListRegions reports the region full until the
// pods are gone. It fills every node the apps share, so it does not run in parallel.
func TestARegionIsFullWhileItsNodesHaveNoRoom(t *testing.T) {
	w := p.NewTenant(t)
	availability := func(ctx context.Context) (resourcev1.RegionAvailability, error) {
		response, err := p.User.Resource.ListRegions(
			ctx,
			&resourcev1.ListRegionsRequest{EnvironmentId: w.EnvironmentID},
		)
		if err != nil {
			return 0, err
		}
		for _, region := range response.GetRegions() {
			if region.GetRegion() == p.Region {
				return region.GetAvailability(), nil
			}
		}
		return 0, fmt.Errorf("region %s is not listed: %v", p.Region, response.GetRegions())
	}
	waitFor := func(want resourcev1.RegionAvailability) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		if err := platform.Poll(ctx, func(ctx context.Context) error {
			got, err := availability(ctx)
			if err == nil && got != want {
				err = fmt.Errorf("region %s is %v, want %v", p.Region, got, want)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(resourcev1.RegionAvailability_REGION_AVAILABILITY_AVAILABLE)

	var stored []byte
	if err := p.DB.QueryRow(t.Context(), "SELECT capacity_nodes FROM cluster_heartbeats WHERE cluster_id = $1",
		p.ClusterID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	var nodes []struct {
		Name string `json:"name"`
		CPU  int64  `json:"cpuMillicores"`
	}
	if err := json.Unmarshal(stored, &nodes); err != nil {
		t.Fatal(err)
	}
	p.MustKubectl(t, "create", "namespace", fillerNamespace)
	p.DeleteOnCleanup(t, "namespace", fillerNamespace)
	var manifest strings.Builder
	for i, node := range nodes {
		fmt.Fprintf(&manifest, `---
apiVersion: v1
kind: Pod
metadata: {name: filler-%d, namespace: %s}
spec:
  nodeName: %s
  terminationGracePeriodSeconds: 0
  containers:
  - name: filler
    image: %s
    resources: {requests: {cpu: %dm, memory: 16Mi}}
`, i, fillerNamespace, node.Name, p.PublicImage, max(node.CPU-50, 1))
	}
	p.MustApply(t, manifest.String())
	waitFor(resourcev1.RegionAvailability_REGION_AVAILABILITY_FULL)

	p.MustKubectl(t, "-n", fillerNamespace, "delete", "pods", "--all", "--wait=true", "--timeout=60s")
	waitFor(resourcev1.RegionAvailability_REGION_AVAILABILITY_AVAILABLE)
}
