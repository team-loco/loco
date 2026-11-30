import { useQuery } from "@connectrpc/connect-query";
import { useWorkspace } from "@/hooks/useWorkspace";
import { DAY_MS } from "@/lib/time";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";

/** How far back events are kept, in milliseconds; undefined while the config loads or reports none. */
export function useEventsRetention(): number | undefined {
	const { data, error } = useQuery(getConfig, {});
	if (error !== null) throw error;
	const keep = data?.historyRetention?.events;
	if (keep === undefined) return undefined;
	const ms = Number(keep.seconds) * 1000 + keep.nanos / 1_000_000;
	return ms > 0 ? ms : undefined;
}

const INSTALL_RETENTION = {
	logDays: "logRetentionDays",
	traceDays: "traceRetentionDays",
	metricDays: "metricRetentionDays",
} as const;

/** How far back the scope keeps the signal, in ms: the workspace's retention, else the install's or the system's; undefined while loading. */
export function useTelemetryRetention(
	signal: "logDays" | "traceDays" | "metricDays",
	orgId: string | null,
	workspaceId: string | null,
): number | undefined {
	const { data, error } = useQuery(getConfig, {});
	if (error !== null) throw error;
	const { workspace, isLoading } = useWorkspace(orgId, workspaceId);
	if (isLoading || data === undefined) return undefined;
	const days =
		workspaceId === null
			? data.systemRetentionDays
			: (workspace?.effectiveRetention?.[signal] ?? data.countLimits?.[INSTALL_RETENTION[signal]]);
	return days === undefined ? undefined : days * DAY_MS;
}
