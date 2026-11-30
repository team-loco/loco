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

/** How far back the workspace, or the installation for a null workspace, keeps the signal, in ms; undefined while loading. */
export function useTelemetryRetention(
	signal: "logDays" | "traceDays" | "metricDays",
	orgId: string | null,
	workspaceId: string | null,
): number | undefined {
	const config = useQuery(getConfig, {}, { enabled: workspaceId === null });
	if (config.error !== null) throw config.error;
	const { workspace } = useWorkspace(orgId, workspaceId);
	const days = workspaceId === null ? config.data?.systemRetentionDays : workspace?.effectiveRetention?.[signal];
	return days === undefined ? undefined : days * DAY_MS;
}
