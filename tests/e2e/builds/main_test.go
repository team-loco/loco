// Package builds runs the suites that need a worker that builds images, against one install with
// builds enabled and the static registry accounts.
package builds

import (
	"flag"
	"os"
	"testing"

	"github.com/team-loco/loco/tests/e2e/platform"
)

var p = platform.New(platform.Features{Name: "builds", Builds: true, FakeGitHub: true})

// parallelTests keeps a waiting build from starving. The node fits about one build at a time, and Kubernetes
// starts waiting pods in no fixed order: beside one other test, a build waits only for the few builds
// that test has already started.
const parallelTests = "2"

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", parallelTests); err != nil {
		panic(err)
	}
	os.Exit(p.Run(m))
}
