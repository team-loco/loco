import type { PersistedClient } from "@tanstack/react-query-persist-client";

const BIGINT = "$bigint";

/** Writes the persisted query cache as JSON; protobuf int64 fields are bigints, which JSON cannot hold. */
export function serializeQueryCache(client: PersistedClient): string {
	return JSON.stringify(client, (_key, value: unknown) =>
		typeof value === "bigint" ? { [BIGINT]: value.toString() } : value,
	);
}

/** Reads a cache written by serializeQueryCache, restoring its bigints. */
export function deserializeQueryCache(cached: string): PersistedClient {
	return JSON.parse(cached, (_key, value: unknown) => {
		if (typeof value !== "object" || value === null || !(BIGINT in value)) return value;
		const digits = (value as Record<string, unknown>)[BIGINT];
		return typeof digits === "string" ? BigInt(digits) : value;
	}) as PersistedClient;
}
