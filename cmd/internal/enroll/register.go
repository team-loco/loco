package enroll

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	clusterv1 "github.com/team-loco/loco/gen/go/loco/cluster/v1"
	"github.com/team-loco/loco/internal/rpc"
)

// Target is the registration a worker's operator asks for.
type Target struct {
	Name, Region string
	// RegionSettings names the values that hold Region and their files, for errors.
	RegionSettings string
}

// Registration is what the API needs to do before a worker can enroll.
type Registration struct {
	clients *rpc.Clients
	worker  *Worker
	target  Target

	// Enrolled reports that the API holds the agent key the cluster stores.
	Enrolled bool
	// clusterID is the registration that needs a new token; empty when create registers one.
	clusterID string
	create    *clusterv1.CreateClusterRequest
}

// Plan finds the worker's registration by name and by physical cluster. It changes nothing.
func Plan(ctx context.Context, clients *rpc.Clients, worker *Worker, target Target) (*Registration, error) {
	key, err := worker.clusterKey(ctx)
	if err != nil {
		return nil, err
	}
	listed, err := clients.ClusterAdmin.ListClusters(ctx, &clusterv1.ListClustersRequest{})
	if err != nil {
		return nil, fmt.Errorf("list clusters: %w", err)
	}
	found, err := match(listed.GetClusters(), target.Name, key)
	if err != nil {
		return nil, err
	}
	plan := &Registration{clients: clients, worker: worker, target: target}
	if found == nil {
		plan.create, err = createRequest(ctx, clients, target)
		return plan, err
	}
	if found.GetRegion() != target.Region {
		return nil, fmt.Errorf(
			"cluster %s is registered in region %s, not %s; set %s to %[2]s",
			found.GetId(), found.GetRegion(), target.Region, target.RegionSettings,
		)
	}
	plan.clusterID = found.GetId()
	if found.GetAgentKeyFingerprint() == "" {
		return plan, nil
	}
	stored, err := worker.keyFingerprint(ctx)
	if err != nil {
		return nil, err
	}
	plan.Enrolled = stored == found.GetAgentKeyFingerprint()
	return plan, nil
}

// Apply registers the cluster when the API has no registration, and delivers a join token unless the
// cluster is enrolled. It returns the cluster's ID.
func (r *Registration) Apply(ctx context.Context) (string, error) {
	if r.Enrolled {
		return r.clusterID, nil
	}
	if r.create == nil {
		issued, err := r.clients.ClusterAdmin.IssueJoinToken(
			ctx,
			&clusterv1.IssueJoinTokenRequest{ClusterId: r.clusterID},
		)
		if err != nil {
			return "", fmt.Errorf("issue join token: %w", err)
		}
		return r.clusterID, r.worker.Deliver(ctx, r.clusterID, issued.GetJoinToken())
	}
	created, err := r.clients.ClusterAdmin.CreateCluster(ctx, r.create)
	if err != nil {
		return "", fmt.Errorf("register cluster %s: %w", r.create.GetName(), err)
	}
	if created.GetRegion() != r.target.Region {
		return "", fmt.Errorf(
			"the API registered cluster %s in region %s, not %s; run locoadm cluster pause %[1]s and "+
				"locoadm cluster remove %[1]s, then run the same command again",
			created.GetClusterId(), created.GetRegion(), r.target.Region,
		)
	}
	return created.GetClusterId(), r.worker.Deliver(ctx, created.GetClusterId(), created.GetJoinToken())
}

// match returns the registration of the physical cluster key, a pending one under name, or nil.
func match(clusters []*clusterv1.Cluster, name, key string) (*clusterv1.Cluster, error) {
	for _, cluster := range clusters {
		switch {
		case cluster.GetClusterKey() != key:
			continue
		case cluster.GetRemovedAt() != nil:
			return nil, fmt.Errorf(
				"this Kubernetes cluster is registered as %s, which was removed; run locoadm cluster restore %s "+
					"and locoadm cluster resume %[2]s, then run the same command again",
				cluster.GetName(), cluster.GetId(),
			)
		case cluster.GetName() != name:
			return nil, fmt.Errorf(
				"this Kubernetes cluster is already registered as %s; pass --name %[1]s", cluster.GetName(),
			)
		}
		return cluster, nil
	}
	var pending *clusterv1.Cluster
	for _, cluster := range clusters {
		switch {
		case cluster.GetName() != name || cluster.GetRemovedAt() != nil:
			continue
		case cluster.GetClusterKey() != "":
			return nil, fmt.Errorf(
				"%s is the name of cluster %s, which runs on a different Kubernetes cluster; pass another --name, "+
					"or, if that cluster is gone, run locoadm cluster pause %[2]s and locoadm cluster remove %[2]s",
				name, cluster.GetId(),
			)
		case pending != nil:
			return nil, fmt.Errorf(
				"clusters %s and %s are both named %s and wait to enroll; pause and remove one with "+
					"locoadm cluster pause and locoadm cluster remove", pending.GetId(), cluster.GetId(), name,
			)
		}
		pending = cluster
	}
	return pending, nil
}

// createRequest registers target in its region: an existing region by its code, a new one by the country and
// subdivision from which the API builds that code.
func createRequest(
	ctx context.Context,
	clients *rpc.Clients,
	target Target,
) (*clusterv1.CreateClusterRequest, error) {
	listed, err := clients.RegionAdmin.ListRegions(ctx, &clusterv1.ListRegionsRequest{})
	if err != nil {
		return nil, fmt.Errorf("list regions: %w", err)
	}
	codes := make([]string, 0, len(listed.GetRegions()))
	for _, known := range listed.GetRegions() {
		codes = append(codes, known.GetCode())
	}
	request := &clusterv1.CreateClusterRequest{RequestId: uuid.NewString(), Name: target.Name}
	created, err := newRegion(target, codes)
	if err != nil {
		return nil, err
	}
	if created == nil {
		request.Target = &clusterv1.CreateClusterRequest_Region{Region: target.Region}
	} else {
		request.Target = &clusterv1.CreateClusterRequest_NewRegion{NewRegion: created}
	}
	return request, nil
}
