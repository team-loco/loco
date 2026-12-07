/** The replica name the collectors record as loco.replica: the pod's name after its workload's name. */
export function replicaOf(pod: string, workload: string): string {
	const prefix = `${workload}-`;
	return pod.startsWith(prefix) ? pod.slice(prefix.length) : pod;
}

/** The name of a resource's Deployment; keep in sync with PlacementName in k8sapi/v1alpha1/naming.go. */
export function resourceWorkload(resourceId: string): string {
	return `resource-${resourceId}`;
}
