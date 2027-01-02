// Package capacity decides how many replicas of a size a cluster has room for, from the free room
// its agent last reported for each node and the room the API admitted since.
package capacity

import (
	"slices"
	"time"
)

// Node is the room one schedulable node had free in the cluster's latest capacity report.
type Node struct {
	Name     string `json:"name"`
	Platform string `json:"platform"`
	CPU      int64  `json:"cpuMillicores"`
	Memory   int64  `json:"memoryBytes"`
	Pods     int64  `json:"pods"`
	// ReadySince is when the node's Ready condition last turned true.
	ReadySince time.Time `json:"readySince"`
}

// VolumePool is one server's storage pool in the cluster's latest report, in bytes.
type VolumePool struct {
	Server   string `json:"server"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Promised int64  `json:"promised"`
	Used     int64  `json:"used"`
	Room     int64  `json:"room"`
	Reserve  int64  `json:"reserve"`
}

// MissingPools names the servers without a pool among a cluster's reported pools, and whether any is missing. A
// cluster that reports an empty list has no server that can hold one; nil reports nothing about pools.
func MissingPools(pools []VolumePool) ([]string, bool) {
	var servers []string
	for _, pool := range pools {
		if pool.Size == 0 && !slices.Contains(servers, pool.Server) {
			servers = append(servers, pool.Server)
		}
	}
	reportsNone := pools != nil && len(pools) == 0
	return servers, len(servers) > 0 || reportsNone
}

// UsedShare is the part of the pool that files take; 0 for a pool that has not been made.
func (p VolumePool) UsedShare() float64 {
	return float64(p.Used) / float64(max(p.Size, 1))
}

// PromisedShare is the volumes' sizes as a part of what the pool holds outside its reserve. Above 1, the volumes may
// grow past it. 0 for a pool that has not been made.
func (p VolumePool) PromisedShare() float64 {
	if p.Size == 0 {
		return 0
	}
	return float64(p.Promised) / float64(max(p.Size-p.Reserve, 1))
}

// Overpromised reports whether the volumes may grow past what the pool holds outside its reserve.
func (p VolumePool) Overpromised() bool {
	return p.PromisedShare() > 1
}

// Replica is the CPU in millicores and memory in bytes one replica requests.
type Replica struct {
	CPU    int64
	Memory int64
}

// Hold is room the API admitted that the latest report does not show yet: Count replicas of a size, or,
// with a Node, what one replica takes there beyond the replica it replaces. Deployment is the version it
// was admitted for.
// CanceledBy names the service whose next deploy to the region cancels the hold's placement, and is
// empty when none does.
type Hold struct {
	Deployment string
	Platform   string
	Node       string
	Replica    Replica
	Count      int64
	CanceledBy string
}

// Room is a cluster's latest report and the holds placed since. Reported is false when the
// cluster has not reported its free room.
type Room struct {
	Reported bool
	Nodes    []Node
	Holds    []Hold
}

// Fits returns how many replicas of size, which must be above zero, fit on the nodes of the
// platform. Each hold on a node first takes its room there. Then each other held replica takes room on
// the node with the most CPU free that still fits it, as the scheduler spreads replicas over the least
// allocated nodes; a held replica that fits nowhere takes none.
func (r Room) Fits(platform string, size Replica) int64 {
	var fits int64
	for _, node := range r.free() {
		if node.Platform == platform {
			fits += min(node.CPU/size.CPU, node.Memory/size.Memory, node.Pods)
		}
	}
	return fits
}

// FitsInPlace reports whether the named node, or any node of the platform when name is empty, has
// room for more CPU and memory on top of what a replica it runs takes.
func (r Room) FitsInPlace(platform, name string, more Replica) bool {
	return slices.ContainsFunc(r.free(), func(node Node) bool {
		return node.Platform == platform && (name == "" || node.Name == name) &&
			node.CPU >= more.CPU && node.Memory >= more.Memory
	})
}

// free is the nodes with the room that the holds leave.
func (r Room) free() []Node {
	nodes := slices.Clone(r.Nodes)
	for _, hold := range r.Holds {
		i := slices.IndexFunc(nodes, func(node Node) bool { return node.Name == hold.Node })
		if hold.Node != "" && i >= 0 {
			nodes[i].CPU = max(nodes[i].CPU-hold.Replica.CPU, 0)
			nodes[i].Memory = max(nodes[i].Memory-hold.Replica.Memory, 0)
		}
	}
	for _, hold := range r.Holds {
		if hold.Node != "" {
			continue
		}
		for range hold.Count {
			if best := roomiest(nodes, hold.Platform, hold.Replica); best >= 0 {
				nodes[best].CPU -= hold.Replica.CPU
				nodes[best].Memory -= hold.Replica.Memory
				nodes[best].Pods--
			}
		}
	}
	return nodes
}

// Hold returns the room with one more hold.
func (r Room) Hold(hold Hold) Room {
	r.Holds = append(slices.Clone(r.Holds), hold)
	return r
}

// Without returns the room less the holds of placements a deploy of the service cancels.
func (r Room) Without(service string) Room {
	r.Holds = slices.DeleteFunc(slices.Clone(r.Holds), func(hold Hold) bool { return hold.CanceledBy == service })
	return r
}

func roomiest(nodes []Node, platform string, size Replica) int {
	best := -1
	for i, node := range nodes {
		if node.Platform != platform || !node.holds(size) {
			continue
		}
		if best < 0 || node.CPU > nodes[best].CPU {
			best = i
		}
	}
	return best
}

// holds reports whether the node has room for one more replica of size.
func (n Node) holds(size Replica) bool {
	enough := n.CPU >= size.CPU && n.Memory >= size.Memory
	return enough && n.Pods > 0
}

// Added is how many replicas a deployment with replicas replicas adds to a region at once. A
// service that does not run there adds all of them. A rollout of one that runs current replicas
// there never stops an old replica before a new one is ready and lets the total reach the new
// count plus surgePercent of it, rounded up, so it adds that total less the replicas running, or
// none when that is not positive.
func Added(replicas int32, running bool, current int32, surgePercent int32) int64 {
	if !running {
		return int64(replicas)
	}
	surge := (int64(replicas)*int64(surgePercent) + 99) / 100
	return max(int64(replicas)+surge-int64(current), 0)
}
