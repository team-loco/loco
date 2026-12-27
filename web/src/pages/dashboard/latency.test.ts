import { create } from "@bufbuild/protobuf";
import { LatencyPercentile, LatencyWidgetSchema } from "@gen/loco/user/v1/preferences_pb";
import { expect, test } from "bun:test";

import { latencyRequests } from "./latency";

const DAY_MS = 86_400_000;
const scope = {
	orgId: "o",
	workspaceId: "w",
	environmentId: "e",
	envSlug: "production",
	envName: "production",
	nowMs: 10 * DAY_MS,
};

test("the range before is read only when all of it is retained", () => {
	const settings = create(LatencyWidgetSchema, { percentile: LatencyPercentile.P99 });
	const read = (retentionMs: number) =>
		latencyRequests(settings, scope, { spanMs: DAY_MS, retentionMs, resourceIds: [] });
	expect(read(2 * DAY_MS).comparable).toBe(true);
	expect(read(DAY_MS).comparable).toBe(false);
	expect(read(DAY_MS).prior.endMs).toBe(9 * DAY_MS);
	expect(read(DAY_MS).total.aggregation).toBe("p99");
});
