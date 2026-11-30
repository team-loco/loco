import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { describe, expect, test } from "bun:test";
import { CronRunOutcome, CronRunSchema } from "@gen/loco/deployment/v1/cron_pb";

import { timelineTicks } from "./cronTimeline";

const NOW = Date.UTC(2026, 0, 15, 12, 30);
const HOUR = 3_600_000;
const clock = (ms: number) => new Date(ms).toISOString().slice(11, 16);

function run(id: string, minutesAgo: number, outcome: CronRunOutcome) {
	const at = NOW - minutesAgo * 60_000;
	return create(CronRunSchema, { id, outcome, startedAt: timestampFromMs(at), scheduledAt: timestampFromMs(at) });
}

describe("timelineTicks", () => {
	test("puts a run behind now and a scheduled time ahead of it", () => {
		const ticks = timelineTicks([run("a", 360, CronRunOutcome.FAILED)], [NOW + 6 * HOUR], NOW, clock);
		expect(ticks).toEqual([
			{ key: "a", left: 37.5, kind: "fail", tip: "Failed, 06:30" },
			{ key: `f${(NOW + 6 * HOUR).toString()}`, left: 62.5, kind: "future", tip: "Scheduled, 18:30" },
		]);
	});

	test("drops what falls outside the 24 hours", () => {
		expect(timelineTicks([run("old", 25 * 60, CronRunOutcome.SUCCEEDED)], [NOW + 30 * HOUR], NOW, clock)).toEqual([]);
	});

	test("groups a busy day by hour and names the runs that failed", () => {
		const runs = Array.from({ length: 70 }, (_, i) => run(`r${i.toString()}`, 5 + i * 3, CronRunOutcome.SUCCEEDED));
		runs.push(run("bad", 40, CronRunOutcome.FAILED));
		const ticks = timelineTicks(runs, [], NOW, clock);
		const hour = ticks.find((t) => t.tip.startsWith("11:00"));
		expect(hour?.kind).toBe("fail");
		expect(hour?.tip).toBe("11:00 to 12:00\nFailed at 11:50");
		expect(ticks.every((t) => t.width !== undefined)).toBe(true);
	});
});
