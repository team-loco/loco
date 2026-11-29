import { useQuery } from "@connectrpc/connect-query";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";

export function useObservabilityMaxRange(): number | undefined {
	const { data, error } = useQuery(getConfig, {});
	if (error !== null) throw error;
	const range = data?.observabilityMaxTimeRange;
	if (range === undefined) return undefined;
	return Number(range.seconds) * 1000 + range.nanos / 1_000_000;
}

/** How far back events are kept, in milliseconds; undefined while the config loads. */
export function useEventsRetention(): number | undefined {
	const { data, error } = useQuery(getConfig, {});
	if (error !== null) throw error;
	const keep = data?.historyRetention?.events;
	if (keep === undefined) return undefined;
	return Number(keep.seconds) * 1000 + keep.nanos / 1_000_000;
}
