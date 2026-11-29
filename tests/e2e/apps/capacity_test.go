package apps

import (
	"strings"
	"testing"

	"github.com/team-loco/loco/internal/locofile"
	"github.com/team-loco/loco/tests/e2e/platform"
)

// TestADeployThatDoesNotFitIsRefused deploys ten replicas of the largest size, 20 cores and 40Gi in
// all, which the e2e cluster's nodes have no room for, and expects the API to refuse it up front.
func TestADeployThatDoesNotFitIsRefused(t *testing.T) {
	t.Parallel()
	w := p.NewTenant(t)
	const app = "e2e-too-big"
	dir := t.TempDir()
	service := platform.ImageService(p.PublicImage)
	service.Regions = map[string]locofile.Region{p.Region: {
		CPU: "2000m", Memory: "4Gi", Replicas: &locofile.Replicas{Min: new(int32(10)), Max: new(int32(10))},
	}}
	platform.WriteLocoFile(t, dir, locofile.File{Partial: app, Services: map[string]locofile.Service{app: service}})

	result := w.Loco(t.Context(), dir, nil, "deploy", "--yes")
	if result.Err == nil {
		t.Fatalf("deploy of 20 cores succeeded:\n%s", result.Output())
	}
	t.Logf("deploy refusal:\n%s", result.Output())
	// The CLI wraps the message to the terminal width.
	output := strings.Join(strings.Fields(result.Output()), " ")
	for _, want := range []string{
		"not enough free room: " + p.Region + " has room right now for ",
		"of the 10 replicas the deployment starts at once, 2000m CPU and 4Gi memory each",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("deploy refusal:\n%s\nwant it to say %q", result.Output(), want)
		}
	}
}
