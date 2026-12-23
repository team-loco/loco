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

	laggard   = "south"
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
	const undo = "helm rollback loco-control-plane 1"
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
			requireRule(t, Versions{Target: tc.target}.CheckInstalled(ControlPlane, tc.installed, undo), tc.want)
			allowed := Versions{Target: tc.target, AllowUnknown: true}
			requireRule(t, allowed.CheckInstalled(ControlPlane, tc.installed, undo), tc.wantWithFlag)
		})
	}
}

// step upgrades the control plane or the worker to a version.
type step struct{ chart, version string }

// check applies the rules to one step from the versions a control plane and its worker run.
func (s step) check(control, worker string) error {
	rules := Versions{Target: s.version}
	if s.chart == Worker {
		if err := rules.CheckInstalled(Worker, worker, ""); err != nil {
			return err
		}
		return rules.CheckControlPlane(control, worker)
	}
	if err := rules.CheckInstalled(ControlPlane, control, ""); err != nil {
		return err
	}
	if !rules.NeedsWorkers(control) {
		return nil
	}
	return rules.CheckWorkers(control, []*clusterv1.Cluster{{Id: "id-south", Name: laggard, AgentVersion: &worker}})
}

func TestRefusedUpgradeNamesARouteTheRulesAccept(t *testing.T) {
	t.Parallel()
	const (
		oneOne, oneTwo, oneThree = "1.1.0", "1.2.0", "1.3.0"
		oneFour, major           = "1.4.0", "2.0.0"
	)
	for name, tc := range map[string]struct {
		control, worker string
		refused         step
		want            string
		// route is what want says to do; empty when it says there is none.
		route []step
	}{
		"control plane with a worker behind it": {
			oneTwo, oneOne, step{ControlPlane, oneThree},
			"south runs 1.1.0: upgrade it with locoadm 1.2.0 first. If it is gone, run locoadm cluster pause id-south and " +
				"locoadm cluster remove id-south, with --force if it still has workloads",
			[]step{{Worker, oneTwo}, {ControlPlane, oneThree}},
		},
		"control plane two minors ahead": {
			oneOne, oneOne, step{ControlPlane, oneThree},
			"upgrade the control plane and then its workers to Loco 1.2 first",
			[]step{{ControlPlane, oneTwo}, {Worker, oneTwo}, {ControlPlane, oneThree}},
		},
		"control plane to a new major": {
			oneFour, oneFour, step{ControlPlane, major},
			"a new major version is not supported while workers are registered: south", nil,
		},
		"worker behind a control plane that is not there yet": {
			oneTwo, oneOne, step{Worker, oneThree}, "upgrade this worker with locoadm 1.2.0 first",
			[]step{{Worker, oneTwo}, {ControlPlane, oneThree}, {Worker, oneThree}},
		},
		"worker level with its control plane": {
			oneTwo, oneTwo, step{Worker, oneThree}, "upgrade the control plane first",
			[]step{{ControlPlane, oneThree}, {Worker, oneThree}},
		},
		"worker two minors ahead": {
			oneTwo, oneTwo, step{Worker, oneFour}, "upgrade the control plane and then this worker to Loco 1.3 first",
			[]step{{ControlPlane, oneThree}, {Worker, oneThree}, {ControlPlane, oneFour}, {Worker, oneFour}},
		},
		"worker moved to an older control plane": {
			oneTwo, oneThree, step{Worker, oneThree}, "upgrade the control plane first",
			[]step{{ControlPlane, oneThree}, {Worker, oneThree}},
		},
		"worker to a new major": {
			oneFour, oneFour, step{Worker, major},
			"a new major version is not supported while workers are registered", nil,
		},
		"worker too old for its control plane": {
			oneFour, oneOne, step{Worker, oneTwo}, "use locoadm 1.4.0", []step{{Worker, oneFour}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.ErrorContains(t, tc.refused.check(tc.control, tc.worker), tc.want)
			control, worker := tc.control, tc.worker
			for _, next := range tc.route {
				require.NoError(t, next.check(control, worker), "%s to %s", next.chart, next.version)
				if next.chart == Worker {
					worker = next.version
				} else {
					control = next.version
				}
			}
		})
	}
}

func TestWorkersWithoutAComparableVersion(t *testing.T) {
	t.Parallel()
	const blocked = "south runs 1.1.9"
	for name, tc := range map[string]struct{ east, west, want, wantWithFlag string }{
		"one minor behind":  {east: current, west: "1.2.0"},
		"commit build":      {east: current, west: commitBuild, want: needsFlag},
		"commit and behind": {east: commitBuild, west: twoBehind, want: blocked, wantWithFlag: blocked},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			workers := []*clusterv1.Cluster{
				{Id: "id-east", Name: "east", AgentVersion: &tc.east},
				{Id: "id-south", Name: laggard, AgentVersion: &tc.west},
			}
			requireRule(t, Versions{Target: next}.CheckWorkers(current, workers), tc.want)
			requireRule(t, Versions{Target: next, AllowUnknown: true}.CheckWorkers(current, workers), tc.wantWithFlag)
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
			requireRule(t, Versions{Target: tc.target}.CheckControlPlane(tc.api, next), tc.want)
			requireRule(
				t,
				Versions{Target: tc.target, AllowUnknown: true}.CheckControlPlane(tc.api, next),
				tc.wantWithFlag,
			)
		})
	}
}
