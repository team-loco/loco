package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	genDb "github.com/team-loco/loco/api/gen/db"
	"github.com/team-loco/loco/api/pkg/advisorylock"
	"github.com/team-loco/loco/api/pkg/capacity"
	"github.com/team-loco/loco/api/pkg/configplan"
	"github.com/team-loco/loco/api/pkg/converter"
	"github.com/team-loco/loco/api/pkg/servicedefaults"
	"github.com/team-loco/loco/internal/rpcerr"
	"github.com/team-loco/loco/internal/workloadplatform"
	locoControllerV1 "github.com/team-loco/loco/k8sapi/v1alpha1"
)

var errNoRoom = rpcerr.NewCoded(connect.CodeFailedPrecondition, "not enough free room")

// regionDemand is what one region of a deployment of a resource environment asks of its cluster:
// replicas of a size on the platform, autoscaled or not, beside the placements the environment
// runs.
type regionDemand struct {
	service    string
	region     string
	platform   string
	cpu        string
	memory     string
	replicas   int32
	autoscaled bool
	// replaced is the replica that stops before the new one starts, nil for a rollout that surges or has
	// none to stop.
	replaced *runningReplica
	resource uuid.UUID
	cluster  uuid.UUID
	running  []genDb.ListRunningPlacementsRow
}

// admit checks room for the rollout from the requested or ready count, or the desired count when autoscaled.
func (d regionDemand) admit(room capacity.Room) (capacity.Hold, error) {
	size, err := replicaSize(d.cpu, d.memory)
	if err != nil {
		return capacity.Hold{}, err
	}
	replicas, running, current := d.replicas, false, int32(0)
	for _, placed := range d.running {
		if placed.ResourceID == d.resource && placed.ClusterID == d.cluster {
			running, current = true, max(placed.DesiredReplicas, placed.ReadyReplicas)
			if d.autoscaled {
				current = max(current, placed.ObservedDesiredReplicas)
			}
		}
	}
	if d.autoscaled {
		replicas = max(replicas, current)
	}
	if running && d.replaced != nil {
		return d.admitInPlace(room, size)
	}
	room = room.Without(d.service)
	added := capacity.Added(replicas, running, current, locoControllerV1.RolloutSurgePercent)
	if added == 0 {
		return capacity.Hold{}, nil
	}
	if !room.Reported {
		return capacity.Hold{}, errNoRoom.Detail(
			"%s has not reported its free room yet, so it has room for none of the %d replicas "+
				"the deployment starts at once, %s CPU and %s memory each",
			d.region, added, d.cpu, d.memory)
	}
	if fits := room.Fits(d.platform, size); fits < added {
		return capacity.Hold{}, errNoRoom.Detail(
			"%s has room right now for %d of the %d replicas the deployment starts at once, %s CPU and %s memory each",
			d.region, fits, added, d.cpu, d.memory)
	}
	return capacity.Hold{Platform: d.platform, Replica: size, Count: added}, nil
}

// runningReplica is the version and size of the replica a service runs and its node, empty while none is reported.
type runningReplica struct {
	deployment string
	size       capacity.Replica
	node       string
}

// admitInPlace checks that the node of the replaced replica has room for what the new one takes beyond
// it, and admits that much. A hold of the replaced replica that this deploy cancels goes into the new one.
func (d regionDemand) admitInPlace(room capacity.Room, size capacity.Replica) (capacity.Hold, error) {
	reported := d.replaced.size
	room.Holds = slices.DeleteFunc(slices.Clone(room.Holds), func(hold capacity.Hold) bool {
		if hold.Deployment != d.replaced.deployment || hold.CanceledBy != d.service {
			return false
		}
		reported.CPU -= hold.Replica.CPU
		reported.Memory -= hold.Replica.Memory
		return true
	})
	room = room.Without(d.service)
	more := capacity.Replica{
		CPU: max(size.CPU-reported.CPU, 0), Memory: max(size.Memory-reported.Memory, 0),
	}
	if more == (capacity.Replica{}) {
		return capacity.Hold{}, nil
	}
	if !room.Reported || !room.FitsInPlace(d.platform, d.replaced.node, more) {
		return capacity.Hold{}, errNoRoom.Detail(
			"%s has no room right now to grow the replica with the volume to %s CPU and %s memory",
			d.region, d.cpu, d.memory)
	}
	return capacity.Hold{Platform: d.platform, Node: d.replaced.node, Replica: more, Count: 1}, nil
}

// replacedReplica is the replica a deployment of a service with a volume stops before it starts its own,
// nil where no replica has a node.
func replacedReplica(
	ctx context.Context, q genDb.Querier, resourceID, environmentID, clusterID uuid.UUID,
) (*runningReplica, error) {
	replica, err := q.GetRunningReplica(ctx, genDb.GetRunningReplicaParams{
		ResourceID: resourceID, EnvironmentID: environmentID, ClusterID: clusterID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get running replica: %w", err)
	}
	size, err := replicaSize(replica.Cpu, replica.Memory)
	if err != nil {
		return nil, err
	}
	return &runningReplica{deployment: replica.DeploymentID.String(), size: size, node: replica.Node}, nil
}

// serviceKey names a resource environment as ListClusterCapacityHolds does.
func serviceKey(resourceID, environmentID uuid.UUID) string {
	return resourceID.String() + "/" + environmentID.String()
}

func replicaSize(cpu, memory string) (capacity.Replica, error) {
	cpuQuantity, err := servicedefaults.ParseCPU(cpu)
	if err != nil {
		return capacity.Replica{}, &invalidSpecError{err: err}
	}
	memoryQuantity, err := servicedefaults.ParseMemory(memory)
	if err != nil {
		return capacity.Replica{}, &invalidSpecError{err: err}
	}
	return capacity.Replica{CPU: cpuQuantity.MilliValue(), Memory: memoryQuantity.Value()}, nil
}

// clusterRoom reads the cluster's latest capacity report and the room admitted since it.
func clusterRoom(ctx context.Context, q genDb.Querier, clusterID uuid.UUID) (capacity.Room, error) {
	report, err := q.GetClusterCapacityReport(ctx, clusterID)
	if errors.Is(err, pgx.ErrNoRows) {
		return capacity.Room{}, nil
	}
	if err != nil {
		return capacity.Room{}, fmt.Errorf("get capacity report: %w", err)
	}
	if report.CapacityReportedAt == nil {
		return capacity.Room{}, nil
	}
	room := capacity.Room{Reported: true}
	if err = json.Unmarshal(report.CapacityNodes, &room.Nodes); err != nil {
		return capacity.Room{}, fmt.Errorf("decode capacity report: %w", err)
	}
	holds, err := q.ListClusterCapacityHolds(ctx, genDb.ListClusterCapacityHoldsParams{
		ClusterID: clusterID, ReportedAt: *report.CapacityReportedAt,
	})
	if err != nil {
		return capacity.Room{}, fmt.Errorf("list capacity holds: %w", err)
	}
	for _, hold := range holds {
		room.Holds = append(room.Holds, capacity.Hold{
			Deployment: hold.DeploymentID.String(),
			Platform:   hold.Platform,
			Node:       hold.Node,
			Replica:    capacity.Replica{CPU: hold.AdmittedCpuMillicores, Memory: hold.AdmittedMemoryBytes},
			Count:      int64(hold.AdmittedReplicas),
			CanceledBy: hold.CanceledBy,
		})
	}
	return room, nil
}

// admitDeployment locks the free room of each target cluster, in cluster order, and admits the
// deployment's replicas to it. The rollback a cancel starts admits nothing: it restores what its
// regions ran before the canceled deployment, whose room is already taken.
func admitDeployment(ctx context.Context, qtx *genDb.Queries, d newDeployment) (map[uuid.UUID]capacity.Hold, error) {
	admitted := make(map[uuid.UUID]capacity.Hold, len(d.targets))
	// A bucket's pod size is a setting of its worker cluster, which the API does not size, and a volume
	// runs nothing.
	if d.restores || d.storage != nil {
		return admitted, nil
	}
	running, err := qtx.ListRunningPlacements(ctx, genDb.ListRunningPlacementsParams{
		EnvironmentID: d.params.EnvironmentID, ResourceIds: []uuid.UUID{d.params.ResourceID},
	})
	if err != nil {
		return nil, fmt.Errorf("list running placements: %w", err)
	}
	targets := slices.SortedFunc(slices.Values(d.targets), func(a, b placementTarget) int {
		return bytes.Compare(a.clusterID[:], b.clusterID[:])
	})
	for _, target := range targets {
		if err = qtx.LockClusterCapacity(ctx, genDb.LockClusterCapacityParams{
			Class: advisorylock.ClusterCapacity, ClusterID: target.clusterID,
		}); err != nil {
			return nil, fmt.Errorf("lock cluster capacity: %w", err)
		}
		room, roomErr := clusterRoom(ctx, qtx, target.clusterID)
		if roomErr != nil {
			return nil, roomErr
		}
		region := d.region(target.region)
		if invalid := converter.ProtoToResourcesSpec(region).Validate(); invalid != nil {
			return nil, &invalidSpecError{err: invalid}
		}
		demand := regionDemand{
			service: serviceKey(d.params.ResourceID, d.params.EnvironmentID),
			region:  target.region, platform: d.platform(), cpu: region.GetCpu(),
			memory: region.GetMemory(), replicas: region.GetMinReplicas(),
			autoscaled: region.GetScalers().GetEnabled(), resource: d.params.ResourceID, cluster: target.clusterID,
			running: running,
		}
		if d.service.GetVolume() != nil {
			if demand.replaced, err = replacedReplica(
				ctx, qtx, d.params.ResourceID, d.params.EnvironmentID, target.clusterID,
			); err != nil {
				return nil, err
			}
		}
		admitted[target.clusterID], err = demand.admit(room)
		if err != nil {
			return nil, err
		}
	}
	return admitted, nil
}

// roomErrors reports each region an apply of the operations deploys to whose cluster has no room
// for the replicas it adds. It admits the services in operation order, as the apply does, so a
// later service sees the room the earlier ones take.
func roomErrors(
	ctx context.Context,
	q genDb.Querier,
	operations []configplan.Operation,
	clusters []genDb.ListEligibleClustersRow,
	live liveEnvironment,
	environmentID uuid.UUID,
	platform workloadplatform.Platform,
) ([]configplan.Error, error) {
	resourceIDs := make([]uuid.UUID, 0, len(operations))
	for _, op := range operations {
		resourceIDs = append(resourceIDs, live.resources[op.Service].ID)
	}
	running, err := q.ListRunningPlacements(ctx, genDb.ListRunningPlacementsParams{
		EnvironmentID: environmentID, ResourceIds: resourceIDs,
	})
	if err != nil {
		return nil, fmt.Errorf("list running placements: %w", err)
	}
	rooms := map[uuid.UUID]capacity.Room{}
	var errs []configplan.Error
	for _, op := range operations {
		regions := deployingRegions(op, live.deployments[live.resources[op.Service].ID])
		if op.NeedsDeploy || len(regions) > 0 {
			if unavailable := volumeClusterError(op, live); unavailable != nil {
				errs = append(
					errs,
					configplan.Error{Service: op.Service, Path: configplan.PathVolume, Err: unavailable},
				)
				continue
			}
		}
		for _, region := range regions {
			clusterID, found := applyCluster(clusters, live, op, region)
			if !found {
				continue
			}
			room, loaded := rooms[clusterID]
			if !loaded {
				if room, err = clusterRoom(ctx, q, clusterID); err != nil {
					return nil, err
				}
			}
			target := op.Desired.Regions[region]
			demand := regionDemand{
				service: serviceKey(live.resources[op.Service].ID, environmentID),
				region:  region, platform: string(platform), cpu: target.CPU, memory: target.Memory,
				replicas: target.MinReplicas, autoscaled: target.Autoscaling != nil,
				resource: live.resources[op.Service].ID, cluster: clusterID, running: running,
			}
			if op.Desired.Mount != nil && op.Desired.Job == nil {
				if demand.replaced, err = replacedReplica(
					ctx,
					q,
					demand.resource,
					environmentID,
					clusterID,
				); err != nil {
					return nil, err
				}
			}
			admitted, admitErr := demand.admit(room)
			if admitErr != nil {
				errs = append(errs, configplan.Error{Service: op.Service, Path: "regions." + region, Err: admitErr})
				continue
			}
			rooms[clusterID] = room.Without(demand.service).Hold(admitted)
		}
	}
	return errs, nil
}

// volumeClusterError is why the cluster that holds the operation's volume takes no deploys, nil when it
// does. A volume the apply creates has no cluster yet.
func volumeClusterError(op configplan.Operation, live liveEnvironment) error {
	if op.Desired.Mount == nil {
		return nil
	}
	volume, held := live.volumes[op.Desired.Mount.Name]
	if !held || volume.ClusterAvailable {
		return nil
	}
	return errVolumeCluster.Detail("%s is in %s", volume.Slug, volume.Region)
}

// applyCluster is the cluster an apply deploys the operation to in region: the one that holds its volume, or the
// region's own.
func applyCluster(
	clusters []genDb.ListEligibleClustersRow, live liveEnvironment, op configplan.Operation, region string,
) (uuid.UUID, bool) {
	if mount := op.Desired.Mount; mount != nil {
		if volume, held := live.volumes[mount.Name]; held && volume.ClusterID != nil {
			return *volume.ClusterID, true
		}
	}
	cluster, found := clusterForRegion(clusters, region)
	return cluster.ID, found
}

// deployingRegions are the regions an apply of the operation deploys to when the request names
// no build: none for a service that waits for a build or stops, every region of a new service,
// and the regions an update affects.
func deployingRegions(op configplan.Operation, live []liveDeployment) []string {
	regions := slices.Sorted(maps.Keys(op.Desired.Regions))
	switch {
	case op.NeedsDeploy || op.Disabled:
		return nil
	case op.Kind == configplan.KindCreate:
		return regions
	default:
		return affectedRegions(live, op.Changes, regions)
	}
}
