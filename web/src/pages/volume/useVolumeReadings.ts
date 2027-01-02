import { useQuery, useTransport } from "@connectrpc/connect-query";
import { useQueries } from "@tanstack/react-query";
import { listVolumeUsage } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { useHeldRead, useHeldReads } from "@/hooks/useHeldError";
import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { DAY_MS } from "@/lib/time";

export const READING_DAYS = 30;
const DAY_SECONDS = DAY_MS / 1000;
const USAGE_REFRESH_MS = 60_000;

/** The gauges a worker reports for a volume something mounts. */
const CAPACITY_METRIC = "k8s.volume.capacity";
const AVAILABLE_METRIC = "k8s.volume.available";

/** A day's average space used; `t` is the day's start. */
export interface Reading {
	t: number;
	used: number;
}

/** How full the volume was when last measured, and how full on each of the last 30 days it was measured. */
export function useVolumeReadings(workspaceId: string, environmentId: string, volumeId: string) {
	const transport = useTransport();
	const latest = useQuery(
		listVolumeUsage,
		{ environmentId, resourceIds: [volumeId] },
		{ refetchInterval: USAGE_REFRESH_MS, enabled: environmentId !== "" },
	);
	const latestError = useHeldRead(latest);
	const [capacity, available] = useQueries({
		queries: [CAPACITY_METRIC, AVAILABLE_METRIC].map((metricName) => ({
			...metricsQueryOptions(transport, {
				workspaceId,
				environmentId,
				resourceIds: [volumeId],
				spanMs: READING_DAYS * DAY_MS,
				intervalSeconds: DAY_SECONDS,
				metricName,
			}),
			enabled: environmentId !== "",
		})),
	});
	const historyError = useHeldReads([capacity!, available!]);

	const usage = latest.data?.volumes.find((volume) => volume.resourceId === volumeId);
	const readings = () => {
		if (capacity?.data === undefined || available?.data === undefined) return undefined;
		const free = new Map(
			available.data.flatMap((series) => series.points).map((p) => [Number(p.timestamp?.seconds ?? 0n), p.value]),
		);
		return capacity.data
			.flatMap((series) => series.points)
			.flatMap((p): Reading[] => {
				const seconds = Number(p.timestamp?.seconds ?? 0n);
				const left = free.get(seconds);
				return left === undefined ? [] : [{ t: seconds * 1000, used: Math.max(0, p.value - left) }];
			});
	};

	return {
		/** Undefined while loading, null for a volume never measured. */
		usage: latest.data === undefined ? undefined : (usage ?? null),
		usageError: latestError,
		retryUsage: latest.refetch,
		readings: readings(),
		readingsError: historyError,
		retryReadings: async () => {
			await Promise.all([capacity?.refetch(), available?.refetch()]);
		},
	};
}

export type VolumeReadings = ReturnType<typeof useVolumeReadings>;
