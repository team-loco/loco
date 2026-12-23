package install

import (
	"testing"

	"github.com/stretchr/testify/require"

	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
)

const (
	current     = "1.2.3"
	next        = "1.3.0"
	twoBehind   = "1.1.9"
	commitBuild = "sha-40b035286d141b97dcce0b6b323a506cd420ed8d"
	localBuild  = "0.0.0-local.gaaaaaaaaaaaa"
	otherBuild  = "0.0.0-local.gbbbbbbbbbbbb"

	needsFlag = "--allow-unknown-version"
)

func requireRule(t *testing.T, err error, want string) {
	t.Helper()
	if want == "" {
		require.NoError(t, err)
		return
	}
	require.ErrorContains(t, err, want)
}

func TestUpgradeNeverDowngrades(t *testing.T) {
	t.Parallel()
	const undo = "helm rollback loco-control-plane --namespace loco-system"
	for _, tc := range []struct{ installed, target, want, wantWithFlag string }{
		{installed: current, target: current},
		{installed: current, target: "v" + current},
		{installed: current, target: "1.2.4"},
		{installed: current, target: next},
		{installed: current, target: "1.9.0"},
		{installed: current, target: "2.0.0"},
		{installed: next + "-rc.1", target: next},
		{installed: next, target: next + "-rc.1", want: undo, wantWithFlag: undo},
		{installed: current, target: "1.2.2", want: undo, wantWithFlag: undo},
		{installed: current, target: twoBehind, want: undo, wantWithFlag: undo},
		{installed: localBuild, target: localBuild},
		{installed: localBuild, target: otherBuild, want: needsFlag},
		{installed: commitBuild, target: current, want: needsFlag},
	} {
		t.Run(tc.installed+" to "+tc.target, func(t *testing.T) {
			t.Parallel()
			requireRule(t, Versions{Target: tc.target}.CheckInstalled(ControlPlane, tc.installed), tc.want)
			allowed := Versions{Target: tc.target, AllowUnknown: true}
			requireRule(t, allowed.CheckInstalled(ControlPlane, tc.installed), tc.wantWithFlag)
		})
	}
}

func TestControlPlaneUpgradeLeavesNoWorkerTooFarBehind(t *testing.T) {
	t.Parallel()
	const blocked = "west runs 1.1.9: upgrade it first or, if it is gone, run locoadm cluster remove id-west"
	for name, tc := range map[string]struct{ east, west, want, wantWithFlag string }{
		"one minor behind":  {east: current, west: "1.2.0"},
		"two minors behind": {east: current, west: twoBehind, want: blocked, wantWithFlag: blocked},
		"older major":       {east: current, west: "0.3.0", want: "west runs 0.3.0", wantWithFlag: "west runs 0.3.0"},
		"commit build":      {east: current, west: commitBuild, want: needsFlag},
		"commit and behind": {east: commitBuild, west: twoBehind, want: blocked, wantWithFlag: blocked},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			workers := []*clusterv1.Cluster{
				{Id: "id-east", Name: "east", AgentVersion: &tc.east},
				{Id: "id-west", Name: "west", AgentVersion: &tc.west},
			}
			requireRule(t, Versions{Target: next}.CheckWorkers(workers), tc.want)
			requireRule(t, Versions{Target: next, AllowUnknown: true}.CheckWorkers(workers), tc.wantWithFlag)
		})
	}
}

func TestOnlyANewMinorCanLeaveAWorkerBehind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		installed, target string
		want              bool
	}{
		{current, current, false},
		{current, "1.2.9", false},
		{current, next, true},
		{current, "2.2.3", true},
		{localBuild, localBuild, false},
		{localBuild, otherBuild, true},
	} {
		got := Versions{Target: tc.target}.NeedsWorkers(tc.installed)
		require.Equal(t, tc.want, got, "%s to %s", tc.installed, tc.target)
	}
}

func TestWorkerStaysWithinItsControlPlane(t *testing.T) {
	t.Parallel()
	const (
		ahead  = "upgrade the control plane first"
		behind = "more than one minor version behind"
	)
	for _, tc := range []struct{ api, target, want, wantWithFlag string }{
		{api: next, target: next},
		{api: next, target: current},
		{api: next, target: "1.3.1", want: ahead, wantWithFlag: ahead},
		{api: next, target: "1.4.0", want: ahead, wantWithFlag: ahead},
		{api: next, target: twoBehind, want: behind, wantWithFlag: behind},
		{api: commitBuild, target: next, want: needsFlag},
	} {
		t.Run(tc.target+" under "+tc.api, func(t *testing.T) {
			t.Parallel()
			requireRule(t, Versions{Target: tc.target}.CheckControlPlane(tc.api), tc.want)
			requireRule(t, Versions{Target: tc.target, AllowUnknown: true}.CheckControlPlane(tc.api), tc.wantWithFlag)
		})
	}
}
