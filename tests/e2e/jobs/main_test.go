// Package jobs runs the suites of scheduled jobs, which wait on real schedule ticks, and of volumes' daily
// copies against an apps-only install (cluster.role=apps).
package jobs

import (
	"os"
	"testing"

	"github.com/team-loco/loco/tests/e2e/platform"
)

var p = platform.New(platform.Features{Name: "jobs", Volumes: true})

func TestMain(m *testing.M) {
	os.Exit(p.Run(m))
}
