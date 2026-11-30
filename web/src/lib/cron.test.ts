import { describe, expect, test } from "bun:test";

import { describeSchedule, frequencyError, scheduleError, shortestGapMinutes } from "./cron";

describe("describeSchedule", () => {
	test("reads common expressions in words", () => {
		expect(describeSchedule("* * * * *")).toBe("Every minute");
		expect(describeSchedule("*/5 * * * *")).toBe("Every 5 minutes");
		expect(describeSchedule("15 * * * *")).toBe("Every hour at minute 15");
		expect(describeSchedule("0 */6 * * *")).toBe("Every 6 hours");
		expect(describeSchedule("30 3 * * *")).toBe("Every day at 03:30");
		expect(describeSchedule("0 9 * * 1-5")).toBe("Every weekday at 09:00");
		expect(describeSchedule("0 9 * * 1,3")).toBe("Every Monday and Wednesday at 09:00");
		expect(describeSchedule("0 4 15 * *")).toBe("On day 15 of every month at 04:00");
	});

	test("reads macros", () => {
		expect(describeSchedule("@daily")).toBe("Every day at 00:00");
		expect(describeSchedule("@HOURLY")).toBe("Every hour on the hour");
	});

	test("returns an expression with no plain reading as written", () => {
		expect(describeSchedule("0 9 1 6 *")).toBe("0 9 1 6 *");
		expect(describeSchedule("0-10 9 * * *")).toBe("0-10 9 * * *");
	});
});

describe("scheduleError", () => {
	test("accepts five fields and macros", () => {
		expect(scheduleError("0 3 * * *")).toBeNull();
		expect(scheduleError("@weekly")).toBeNull();
	});

	test("refuses anything else", () => {
		expect(scheduleError("")).not.toBeNull();
		expect(scheduleError("0 3 * *")).not.toBeNull();
		expect(scheduleError("@sometimes")).not.toBeNull();
	});
});

describe("shortestGapMinutes", () => {
	test("finds the shortest gap on one day", () => {
		const cases: [string, number | null][] = [
			["* * * * *", 1],
			["*/2 * * * *", 2],
			["*/5 * * * *", 5],
			["0,3 * * * *", 3],
			["58,1 * * * *", 3],
			["58,1 9,10 * * 1", 3],
			["5/20 * * * *", 20],
			["0-10/5 8 * * *", 5],
			["0 3 * * *", null],
			["58,1 9,11 * * *", 57],
			["@hourly", null],
			["0 3 * *", null],
		];
		for (const [schedule, gap] of cases) expect([schedule, shortestGapMinutes(schedule)]).toEqual([schedule, gap]);
	});
});

describe("frequencyError", () => {
	test("names the minimum for a schedule under it", () => {
		expect(frequencyError("*/2 * * * *", 300)).toBe("Scheduled times must be at least 5 minutes apart.");
		expect(frequencyError("58,1 * * * *", 300)).not.toBeNull();
	});

	test("accepts a schedule at or over the minimum", () => {
		expect(frequencyError("*/5 * * * *", 300)).toBeNull();
		expect(frequencyError("0 3 * * *", 300)).toBeNull();
		expect(frequencyError("* * * * *", 60)).toBeNull();
	});
});
