import { describe, expect, test } from "bun:test";
import { create } from "@bufbuild/protobuf";
import { GetNodeAllocationsResponseSchema } from "@gen/loco/cluster/v1/cluster_pb";
import { allocationRects, allocationTiles } from "./node-allocation";

function snapshot() {
	return create(GetNodeAllocationsResponseSchema, {
		sample: { id: "source:1000", stale: false },
		node: {
			name: "node-a",
			cpuMillicoresAllocatable: 100000n,
			cpuMillicoresRequested: 50000n,
			memoryBytesAllocatable: 100000n,
			memoryBytesRequested: 50000n,
			resourceCount: 100000,
		},
		top: Array.from({ length: 12 }, (_, index) => ({
			id: `workspace-${index}`,
			name: `env-${index}`,
			kind: "namespace",
			cpuMillicores: 1000n,
			memoryBytes: 1000n,
		})),
		remainder: { id: "other", name: "Other", kind: "other", cpuMillicores: 38000n, memoryBytes: 38000n },
	});
}

describe("node reservation map", () => {
	test("keeps the full server remainder and available capacity in a 14-tile proportional map", () => {
		const data = snapshot();
		const tiles = allocationTiles(data);
		expect(tiles).toHaveLength(14);
		expect(tiles.find((tile) => tile.consumer?.kind === "other")?.value).toBe(38000);
		expect(tiles.find((tile) => tile.available)?.value).toBe(50000);
		const rects = allocationRects(tiles);
		const total = tiles.reduce((sum, tile) => sum + tile.value, 0);
		for (const rect of rects) {
			expect(rect.width * rect.height).toBeCloseTo((rect.value / total) * 10000, 7);
			expect(rect.x + rect.width).toBeLessThanOrEqual(100.00000001);
			expect(rect.y + rect.height).toBeLessThanOrEqual(100.00000001);
		}
		for (const [index, a] of rects.entries()) {
			for (const b of rects.slice(index + 1)) {
				const overlapX = Math.min(a.x + a.width, b.x + b.width) - Math.max(a.x, b.x);
				const overlapY = Math.min(a.y + a.height, b.y + b.height) - Math.max(a.y, b.y);
				expect(Math.max(0, overlapX) * Math.max(0, overlapY)).toBeLessThan(1e-7);
			}
		}
	});
	test("keeps opaque consumer IDs distinct from remainder and available tiles", () => {
		const data = snapshot();
		for (const [index, id] of ["other", "available"].entries()) data.top[index]!.id = id;
		const tiles = allocationTiles(data);
		expect(new Set(tiles.map((tile) => tile.id)).size).toBe(tiles.length);
		expect(tiles.filter((tile) => tile.consumer?.kind === "namespace")).toHaveLength(12);
	});
	test("does not infer available capacity from missing or stale sources", () => {
		for (const state of ["missing", "stale-requests", "stale-capacity"]) {
			const data = snapshot();
			if (state === "missing") data.node!.cpuMillicoresAllocatable = undefined;
			if (state === "stale-requests") data.sample!.stale = true;
			if (state === "stale-capacity") data.node!.capacityStale = true;
			expect(allocationTiles(data).some((tile) => tile.available)).toBe(false);
		}
	});
	test("keeps oversubscribed requests instead of hiding them in negative available space", () => {
		const data = snapshot();
		data.node!.cpuMillicoresAllocatable = 40000n;
		const tiles = allocationTiles(data);
		expect(tiles.reduce((sum, tile) => sum + tile.value, 0)).toBe(50000);
		expect(tiles.some((tile) => tile.available)).toBe(false);
	});
	test("uses response-owned metric and workspace scope for the selected map", () => {
		const data = snapshot();
		data.memory = true;
		data.workspaceId = "workspace-0";
		data.remainder = undefined;
		data.top = [{ ...data.top[0]!, kind: "resource", cpuMillicores: 9000n, memoryBytes: 2000n }];
		expect(allocationTiles(data).map((tile) => tile.value)).toEqual([2000]);
	});
});
