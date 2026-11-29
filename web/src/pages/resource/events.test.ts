import { create } from "@bufbuild/protobuf";
import { describe, expect, test } from "bun:test";
import { EventSchema } from "@gen/loco/event/v1/event_pb";
import { runtimeEvent } from "@/lib/runtime-events";
import { msToTimestamp } from "@/lib/time";
import { recentWarningCount } from "./events";

const NOW_MS = Date.UTC(2026, 10, 8, 12);
function event(reason: string, type: string, minutesAgo: number, placementId = "p1") {
	return runtimeEvent(
		create(EventSchema, {
			id: `${placementId}-${minutesAgo.toString()}`,
			type,
			reason,
			data: { placementId },
			occurredAt: msToTimestamp(NOW_MS - minutesAgo * 60_000),
		}),
	);
}
describe("runtime events", () => {
	test("counts degradation transitions in the last hour", () => {
		expect(
			recentWarningCount(
				[
					event("restarting", "resource.degraded", 5),
					event("", "resource.recovered", 1),
					event("health_check_failing", "resource.degraded", 59),
					event("restarting", "resource.degraded", 61),
					event("restarting", "resource.degraded", -1),
				],
				NOW_MS,
			),
		).toBe(2);
	});
});
