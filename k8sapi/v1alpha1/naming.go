package v1alpha1

import "strings"

const (
	workloadNamePrefix    = "resource-"
	volumeClaimNamePrefix = "volume-"
)

// VolumeCopyNamespace holds the temporary disks and the Jobs of volume backups and restores. charts/loco-worker
// makes it.
const VolumeCopyNamespace = "loco-volume-copies"

// RolloutSurgePercent is the share of a Placement's replicas, rounded up, a rollout starts
// beyond the replica count before it stops an old replica. The API admits that room before a
// deployment.
const RolloutSurgePercent = 25

// PlacementName names a resource's placement and workloads within its environment namespace.
func PlacementName(resourceID string) string {
	return workloadNamePrefix + resourceID
}

// VolumeClaimName names the claim that holds a volume's disk within its environment namespace.
func VolumeClaimName(volumeID string) string {
	return volumeClaimNamePrefix + volumeID
}

// VolumePlacementName names the placement of the volume a claim of the name belongs to, in the claim's namespace.
func VolumePlacementName(claimName string) string {
	return PlacementName(strings.TrimPrefix(claimName, volumeClaimNamePrefix))
}

// ReplicaName names a replica of a resource's Deployment by its pod name after the Deployment's
// name, as the collectors record it in loco.replica.
func ReplicaName(resourceID, podName string) string {
	return strings.TrimPrefix(podName, PlacementName(resourceID)+"-")
}

// EnvironmentNamespace names the workload namespace of one environment.
func EnvironmentNamespace(prefix, environmentID string) string {
	return prefix + environmentID
}
