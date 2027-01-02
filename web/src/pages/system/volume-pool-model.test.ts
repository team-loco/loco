import { create } from "@bufbuild/protobuf";
import { VolumePoolSchema } from "@gen/loco/cluster/v1/cluster_pb";
import { expect, test } from "bun:test";

import { poolProblems, poolShare } from "./volume-pool-model";

const pool = (size: bigint, promised: bigint, used: bigint, reserve = 0n) =>
	create(VolumePoolSchema, { sizeBytes: size, promisedBytes: promised, usedBytes: used, reserveBytes: reserve });

test("a pool is nearly full from the alert percent on", () => {
	expect(poolProblems(pool(100n, 50n, 79n), 80)).toEqual([]);
	expect(poolProblems(pool(100n, 50n, 80n), 80)).toEqual(["Nearly full"]);
});

test("promising more than the pool holds is said", () => {
	expect(poolProblems(pool(100n, 101n, 10n), 80)).toEqual(["More promised than it holds"]);
});

test("a server without a pool says only that", () => {
	expect(poolProblems(pool(0n, 10n, 0n), 80)).toEqual(["No pool"]);
});

test("the bar scales to the promises when they exceed the pool", () => {
	expect(poolShare(pool(100n, 200n, 50n, 20n))).toEqual({ used: 25, promised: 100, reserveStart: 40, reserve: 10 });
});
