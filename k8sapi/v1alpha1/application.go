package v1alpha1

const (
	workloadNamePrefix           = "resource-"
	FinalizerAppResourcesCleanup = "infra.loco.io/app-resources-cleanup"
)

// RolloutSurgePercent is the share of an Application's replicas, rounded up, a rollout starts
// beyond the replica count before it stops an old replica. The API admits that room before a
// deployment.
const RolloutSurgePercent = 25

// ApplicationName identifies one placement in the control namespace.
func ApplicationName(placementID string) string {
	return "placement-" + placementID
}

// WorkloadName identifies a resource's objects within its environment namespace.
func WorkloadName(resourceID string) string {
	return workloadNamePrefix + resourceID
}

// EnvironmentNamespace names the workload namespace of one environment.
func EnvironmentNamespace(prefix, environmentID string) string {
	return prefix + environmentID
}
