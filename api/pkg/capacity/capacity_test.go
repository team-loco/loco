package capacity

import "testing"

const amd64 = "linux/amd64"

func TestFitsCountsReplicasPerNode(t *testing.T) {
	replica := Replica{CPU: 500, Memory: 512 << 20}
	cases := []struct {
		name string
		room Room
		size Replica
		fits int64
	}{
		{name: "the tightest resource of each node decides", size: replica, fits: 3, room: Room{Nodes: []Node{
			{Platform: amd64, CPU: 1200, Memory: 4 << 30, Pods: 10},
			{Platform: amd64, CPU: 4000, Memory: 512 << 20, Pods: 10},
			{Platform: amd64, CPU: 4000, Memory: 4 << 30, Pods: 0},
		}}},
		{name: "room scattered over nodes fits nothing", size: Replica{CPU: 2000, Memory: 1 << 30}, fits: 0,
			room: Room{Nodes: []Node{
				{Platform: amd64, CPU: 1000, Memory: 4 << 30, Pods: 10},
				{Platform: amd64, CPU: 1000, Memory: 4 << 30, Pods: 10},
			}}},
		{name: "nodes of another platform do not count", size: replica, fits: 1, room: Room{Nodes: []Node{
			{Platform: amd64, CPU: 500, Memory: 1 << 30, Pods: 10},
			{Platform: "linux/arm64", CPU: 4000, Memory: 4 << 30, Pods: 10},
		}}},
		{name: "held replicas take the roomiest node first", size: Replica{CPU: 1500, Memory: 1 << 20}, fits: 0,
			room: Room{
				Nodes: []Node{
					{Platform: amd64, CPU: 1000, Memory: 1 << 30, Pods: 10},
					{Platform: amd64, CPU: 2000, Memory: 1 << 30, Pods: 10},
				},
				Holds: []Hold{{Platform: amd64, Replica: Replica{CPU: 1000, Memory: 1 << 20}, Count: 1}},
			}},
		{name: "a held replica that fits nowhere takes nothing", size: replica, fits: 2, room: Room{
			Nodes: []Node{{Platform: amd64, CPU: 1000, Memory: 1 << 30, Pods: 10}},
			Holds: []Hold{{Platform: amd64, Replica: Replica{CPU: 2000, Memory: 1 << 20}, Count: 1}},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.room.Fits(amd64, tc.size); got != tc.fits {
				t.Fatalf("Fits = %d, want %d", got, tc.fits)
			}
		})
	}
}

func TestHoldLeavesTheRoomItCameFromUnchanged(t *testing.T) {
	room := Room{Nodes: []Node{{Platform: amd64, CPU: 1000, Memory: 1 << 30, Pods: 10}}}
	held := room.Hold(Hold{Platform: amd64, Replica: Replica{CPU: 500, Memory: 1 << 20}, Count: 1})
	if room.Fits(amd64, Replica{CPU: 500, Memory: 1 << 20}) != 2 ||
		held.Fits(amd64, Replica{CPU: 500, Memory: 1 << 20}) != 1 {
		t.Fatalf("room fits %d and held room %d, want 2 and 1",
			room.Fits(amd64, Replica{CPU: 500, Memory: 1 << 20}), held.Fits(amd64, Replica{CPU: 500, Memory: 1 << 20}))
	}
}

func TestAddedCountsTheRolloutSurge(t *testing.T) {
	cases := []struct {
		name              string
		replicas, current int32
		running           bool
		added             int64
	}{
		{name: "a new region starts every replica", replicas: 3, added: 3},
		{name: "a redeploy starts a quarter more, rounded up", replicas: 3, current: 3, running: true, added: 1},
		{name: "a scale up adds the difference and the surge", replicas: 8, current: 2, running: true, added: 8},
		{
			name:     "a small scale down still surges past the running count",
			replicas: 9,
			current:  10,
			running:  true,
			added:    2,
		},
		{
			name:     "a scale down to the running count less the surge adds nothing",
			replicas: 8,
			current:  10,
			running:  true,
		},
		{name: "a deep scale down adds nothing", replicas: 2, current: 8, running: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Added(tc.replicas, tc.running, tc.current, 25); got != tc.added {
				t.Fatalf("Added = %d, want %d", got, tc.added)
			}
		})
	}
}

func TestWithoutDropsOnlyTheHoldsTheServiceCancels(t *testing.T) {
	size := Replica{CPU: 500, Memory: 1 << 20}
	room := Room{
		Nodes: []Node{{Platform: amd64, CPU: 1000, Memory: 1 << 30, Pods: 10}},
		Holds: []Hold{
			{Platform: amd64, Replica: size, Count: 1, CanceledBy: "web"},
			{Platform: amd64, Replica: size, Count: 1, CanceledBy: "api"},
		},
	}
	if got := room.Without("web").Fits(amd64, size); got != 1 {
		t.Fatalf("Fits without web's hold = %d, want 1", got)
	}
	if got := room.Fits(amd64, size); got != 0 {
		t.Fatalf("Fits with both holds = %d, want 0", got)
	}
}

func TestFitsInPlaceLooksOnlyAtTheReplicasNode(t *testing.T) {
	const tight = "tight"
	room := Room{
		Nodes: []Node{
			{Name: tight, Platform: amd64, CPU: 300, Memory: 300},
			{Name: "large", Platform: amd64, CPU: 900, Memory: 900, Pods: 5},
			{Name: "other", Platform: "linux/arm64", CPU: 9000, Memory: 9000, Pods: 5},
		},
		Holds: []Hold{{Platform: amd64, Replica: Replica{CPU: 400, Memory: 400}, Count: 1}},
	}
	for name, test := range map[string]struct {
		node string
		more Replica
		want bool
	}{
		"on a node with no pod slot left": {tight, Replica{CPU: 300}, true},
		"past the node's CPU":             {tight, Replica{CPU: 301}, false},
		"past the node's memory":          {tight, Replica{Memory: 301}, false},
		"into held room":                  {"large", Replica{CPU: 501}, false},
		"any node of the platform":        {"", Replica{CPU: 500, Memory: 500}, true},
		"only on another platform":        {"", Replica{CPU: 1000}, false},
		"on a node that left":             {"gone", Replica{CPU: 1}, false},
	} {
		if got := room.FitsInPlace(amd64, test.node, test.more); got != test.want {
			t.Errorf("%s = %t, want %t", name, got, test.want)
		}
	}
}

func TestAHoldOnANodeTakesRoomOnlyThere(t *testing.T) {
	const grown = "grown"
	size := Replica{CPU: 100, Memory: 100}
	room := Room{Nodes: []Node{
		{Name: "roomy", Platform: amd64, CPU: 1000, Memory: 1000, Pods: 5},
		{Name: grown, Platform: amd64, CPU: 100, Memory: 100},
	}}.Hold(Hold{Platform: amd64, Node: grown, Replica: size, Count: 1})
	if room.FitsInPlace(amd64, grown, Replica{CPU: 1}) {
		t.Error("the node has room that is held")
	}
	if got := room.Fits(amd64, size); got != 5 {
		t.Errorf("Fits = %d, want the roomy node's 5", got)
	}
}

func TestAHoldOnANodeComesBeforeOneThatFloats(t *testing.T) {
	size := Replica{CPU: 150, Memory: 1}
	room := Room{Nodes: []Node{
		{Name: "first", Platform: amd64, CPU: 200, Memory: 10, Pods: 5},
		{Name: "second", Platform: amd64, CPU: 150, Memory: 10, Pods: 5},
	}}.Hold(Hold{Platform: amd64, Replica: size, Count: 1}).
		Hold(Hold{Platform: amd64, Node: "first", Replica: size, Count: 1})
	if got := room.Fits(amd64, size); got != 0 {
		t.Errorf("Fits = %d, want 0 with both nodes held", got)
	}
}
