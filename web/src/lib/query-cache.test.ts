import { describe, expect, test } from "bun:test";
import { createConnectQueryKey } from "@connectrpc/connect-query";
import { queryLogs } from "@gen/loco/observability/v1/observability-ObservabilityService_connectquery";
import { getResource } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { PersistedClient } from "@tanstack/react-query-persist-client";

import { deserializeQueryCache, persistsQuery, serializeQueryCache } from "./query-cache";

const roundTrip = (data: unknown) =>
	(
		deserializeQueryCache(
			serializeQueryCache({ clientState: { queries: [{ state: { data } }] } } as unknown as PersistedClient),
		).clientState.queries[0] as { state: { data: unknown } }
	).state.data;

describe("query cache persistence", () => {
	test("keeps int64 values that JSON alone cannot write", () => {
		const data = { usedBytes: 9007199254740993n, count: 3, nested: [{ seconds: -12n }] };
		expect(roundTrip(data)).toEqual(data);
	});

	test("leaves user data that only resembles the tag unchanged", () => {
		const data = { attributes: { $bigint: "hello" }, labels: { $bigint: "123", team: "web" } };
		expect(roundTrip(data)).toEqual(data);
	});

	test("keeps telemetry answers out of storage", () => {
		expect(persistsQuery(createConnectQueryKey({ schema: queryLogs, cardinality: "finite" }))).toBe(false);
		expect(persistsQuery(createConnectQueryKey({ schema: getResource, cardinality: "finite" }))).toBe(true);
	});
});
