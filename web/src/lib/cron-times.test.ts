import { describe, expect, test } from "bun:test";

import { nextRuns } from "./cron-times";

const AT = Date.UTC(2026, 0, 15, 10, 7, 30);

describe("nextRuns", () => {
	test("steps through minutes", () => {
		expect(nextRuns("*/15 * * * *", "UTC", AT, 3)).toEqual([
			Date.UTC(2026, 0, 15, 10, 15),
			Date.UTC(2026, 0, 15, 10, 30),
			Date.UTC(2026, 0, 15, 10, 45),
		]);
	});

	test("never returns the moment itself", () => {
		expect(nextRuns("0 11 * * *", "UTC", Date.UTC(2026, 0, 15, 11, 0), 1)).toEqual([Date.UTC(2026, 0, 16, 11, 0)]);
	});

	test("reads the schedule in its time zone", () => {
		expect(nextRuns("0 2 * * *", "America/New_York", Date.UTC(2026, 0, 15, 0, 0), 1)).toEqual([
			Date.UTC(2026, 0, 15, 7, 0),
		]);
	});

	test("matches weekday ranges and names", () => {
		const friday = Date.UTC(2026, 0, 16, 12, 0);
		expect(nextRuns("0 9 * * 1-5", "UTC", friday, 2)).toEqual([
			Date.UTC(2026, 0, 19, 9, 0),
			Date.UTC(2026, 0, 20, 9, 0),
		]);
		expect(nextRuns("0 9 * * mon", "UTC", friday, 1)).toEqual([Date.UTC(2026, 0, 19, 9, 0)]);
	});

	test("accepts macros", () => {
		expect(nextRuns("@hourly", "UTC", AT, 1)).toEqual([Date.UTC(2026, 0, 15, 11, 0)]);
	});

	test("matches the day of month", () => {
		expect(nextRuns("30 4 1 * *", "UTC", AT, 1)).toEqual([Date.UTC(2026, 1, 1, 4, 30)]);
	});

	test("returns nothing for text that is not a schedule", () => {
		expect(nextRuns("every day", "UTC", AT, 3)).toEqual([]);
		expect(nextRuns("61 * * * *", "UTC", AT, 3)).toEqual([]);
	});
});
