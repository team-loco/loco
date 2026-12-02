package v1alpha1

const (
	workloadNamePrefix           = "resource-"
	FinalizerAppResourcesCleanup = "infra.loco.io/app-resources-cleanup"
)

// RolloutSurgePercent is the share of an Placement's replicas, rounded up, a rollout starts
// beyond the replica count before it stops an old replica. The API admits that room before a
// deployment.
const RolloutSurgePercent = 25

// PlacementName names a resource's placement and workloads within its environment namespace.
func PlacementName(resourceID string) string {
	return workloadNamePrefix + resourceID
}

// EnvironmentNamespace names the workload namespace of one environment.
func EnvironmentNamespace(prefix, environmentID string) string {
	return prefix + environmentID
}
