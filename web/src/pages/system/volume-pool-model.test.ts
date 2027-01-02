import { create } from "@bufbuild/protobuf";
import { VolumePoolSchema } from "@gen/loco/cluster/v1/cluster_pb";
import { expect, test } from "bun:test";

import { poolShare } from "./volume-pool-model";

test("the bar scales to the promises when they exceed the pool", () => {
	const pool = create(VolumePoolSchema, { sizeBytes: 100n, promisedBytes: 200n, usedBytes: 50n, reserveBytes: 20n });
	expect(poolShare(pool)).toEqual({ used: 25, promised: 100, reserveStart: 40, reserve: 10 });
});
