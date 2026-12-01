import type { ClusterCapacity } from "@gen/loco/cluster/v1/cluster_pb";

import { BYTES_PER_MI, formatCpu, formatMemory } from "@/lib/quantity";

export interface Reservation {
	label: string;
	requested: number;
	allocatable: number;
	format: (value: number) => string;
}

export function reservations(capacity: ClusterCapacity): Reservation[] {
	return [
		{
			label: "CPU",
			requested: Number(capacity.cpuMillicoresRequested),
			allocatable: Number(capacity.cpuMillicoresAllocatable),
			format: formatCpu,
		},
		{
			label: "Memory",
			requested: Number(capacity.memoryBytesRequested),
			allocatable: Number(capacity.memoryBytesAllocatable),
			format: (value) => `${formatMemory(value / BYTES_PER_MI)}B`,
		},
		{
			label: "Pod slots",
			requested: capacity.podsAssigned,
			allocatable: capacity.podsAllocatable,
			format: (value) => value.toLocaleString(),
		},
	];
}

export function headroom(reservation: Reservation): string {
	const left = reservation.allocatable - reservation.requested;
	return left < 0 ? `${reservation.format(-left)} over capacity` : `${reservation.format(left)} unreserved`;
}
