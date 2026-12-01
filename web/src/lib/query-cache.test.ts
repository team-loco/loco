import { describe, expect, test } from "bun:test";
import type { PersistedClient } from "@tanstack/react-query-persist-client";

import { deserializeQueryCache, serializeQueryCache } from "./query-cache";

function cacheWith(data: unknown): PersistedClient {
	return {
		timestamp: 1,
		buster: "b",
		clientState: {
			mutations: [],
			queries: [
				{
					queryKey: ["q"],
					queryHash: '["q"]',
					dehydratedAt: 1,
					state: {
						data,
						dataUpdateCount: 1,
						dataUpdatedAt: 1,
						error: null,
						errorUpdateCount: 0,
						errorUpdatedAt: 0,
						fetchFailureCount: 0,
						fetchFailureReason: null,
						fetchMeta: null,
						isInvalidated: false,
						status: "success",
						fetchStatus: "idle",
					},
				},
			],
		},
	};
}

describe("query cache persistence", () => {
	test("keeps int64 values that JSON alone cannot write", () => {
		const data = { usedBytes: 9007199254740993n, count: 3, nested: [{ seconds: -12n }] };
		const restored = deserializeQueryCache(serializeQueryCache(cacheWith(data)));
		expect(restored.clientState.queries[0]?.state.data).toEqual(data);
	});

	test("leaves objects that only look like a marker unchanged", () => {
		const data = { $bigint: 5 };
		const restored = deserializeQueryCache(serializeQueryCache(cacheWith(data)));
		expect(restored.clientState.queries[0]?.state.data).toEqual(data);
	});
});
