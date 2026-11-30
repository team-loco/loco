import { useQuery } from "@connectrpc/connect-query";
import { useWorkspace } from "@/hooks/useWorkspace";
import { DAY_MS } from "@/lib/time";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";

export function useObservabilityMaxRange(): number | undefined {
	const { data, error } = useQuery(getConfig, {});
	if (error !== null) throw error;
	const range = data?.observabilityMaxTimeRange;
	if (range === undefined) return undefined;
	return Number(range.seconds) * 1000 + range.nanos / 1_000_000;
}

/** How far back events are kept, in milliseconds; undefined while the config loads or reports none. */
export function useEventsRetention(): number | undefined {
	const { data, error } = useQuery(getConfig, {});
	if (error !== null) throw error;
	const keep = data?.historyRetention?.events;
	if (keep === undefined) return undefined;
	const ms = Number(keep.seconds) * 1000 + keep.nanos / 1_000_000;
	return ms > 0 ? ms : undefined;
}

export function useTelemetryMaxRange(
	signal: "logDays" | "traceDays" | "metricDays",
	orgId: string,
	workspaceId: string,
): number | undefined {
	const maximum = useObservabilityMaxRange();
	const { workspace } = useWorkspace(orgId || null, workspaceId || null);
	if (workspaceId === "") return maximum;
	const days = workspace?.effectiveRetention?.[signal];
	if (maximum === undefined || days === undefined) return undefined;
	return Math.min(maximum, days * DAY_MS);
}
