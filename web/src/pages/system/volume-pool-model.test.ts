import { create } from "@bufbuild/protobuf";
import { ClusterVolumePoolSchema } from "@gen/loco/admin/v1/storage_pb";
import { VolumePoolSchema } from "@gen/loco/cluster/v1/cluster_pb";
import { expect, test } from "bun:test";

import { poolProblems, poolShare } from "./volume-pool-model";

const reported = (sizeBytes: bigint, flags: { nearFull?: boolean; overpromised?: boolean } = {}) =>
	create(ClusterVolumePoolSchema, { pool: { sizeBytes }, ...flags });

test("a pool's warnings are the ones the API raises", () => {
	expect(poolProblems(reported(100n))).toEqual([]);
	expect(poolProblems(reported(100n, { nearFull: true, overpromised: true }))).toEqual([
		"Nearly full",
		"Promised into the reserve",
	]);
});

test("a server without a pool says only that", () => {
	expect(poolProblems(reported(0n, { overpromised: true }))).toEqual(["No pool"]);
});

test("the bar scales to the promises when they exceed the pool", () => {
	const pool = create(VolumePoolSchema, { sizeBytes: 100n, promisedBytes: 200n, usedBytes: 50n, reserveBytes: 20n });
	expect(poolShare(pool)).toEqual({ used: 25, promised: 100, reserveStart: 40, reserve: 10 });
});
