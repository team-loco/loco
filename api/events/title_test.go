package events_test

import (
	"testing"

	"github.com/team-loco/loco/api/events"
)

func TestTitleLabelsEveryType(t *testing.T) {
	for _, typ := range events.Types {
		if got := events.Title(typ, ""); got == typ {
			t.Errorf("Title(%q) has no label", typ)
		}
	}
}

func TestTitle(t *testing.T) {
	const region, unknown = "us-va-1", "unknown.type"
	for _, tc := range []struct{ typ, region, want string }{
		{events.ResourceDegraded, region, "Degraded in " + region},
		{events.DeploymentFailed, "us-ca-1, us-va-1", "Deploy failed in us-ca-1, us-va-1"},
		{events.ResourceRecovered, "", "Recovered"},
		{events.BuildFailed, region, "Build failed"},
		{unknown, region, unknown},
	} {
		if got := events.Title(tc.typ, tc.region); got != tc.want {
			t.Errorf("Title(%q, %q) = %q, want %q", tc.typ, tc.region, got, tc.want)
		}
	}
}
