import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import type { QueryKey } from "@tanstack/react-query";
import type { PersistedClient } from "@tanstack/react-query-persist-client";

const BIGINT = "$bigint";
const DIGITS = /^-?\d+$/;

/** Writes the persisted query cache as JSON; protobuf int64 fields are bigints, which JSON cannot hold. */
export function serializeQueryCache(client: PersistedClient): string {
	return JSON.stringify(client, (_key, value: unknown) =>
		typeof value === "bigint" ? { [BIGINT]: value.toString() } : value,
	);
}

/** Reads a cache written by serializeQueryCache, restoring its bigints. */
export function deserializeQueryCache(cached: string): PersistedClient {
	return JSON.parse(cached, (_key, value: unknown) => {
		if (typeof value !== "object" || value === null) return value;
		const entries = Object.entries(value);
		if (entries.length !== 1) return value;
		const [[key, digits]] = entries as [[string, unknown]];
		return key === BIGINT && typeof digits === "string" && DIGITS.test(digits) ? BigInt(digits) : value;
	}) as PersistedClient;
}

/** False for telemetry answers (large, short-lived, keyed by user-written attributes), which stay out of storage. */
export function persistsQuery(queryKey: QueryKey): boolean {
	const service = (queryKey[1] as { serviceName?: unknown } | undefined)?.serviceName;
	return service !== ObservabilityService.typeName;
}
