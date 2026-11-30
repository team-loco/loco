import { describe, expect, test } from "bun:test";

import { describeSchedule, scheduleError, scheduleSummary, timeZoneError } from "./cron";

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

describe("scheduleSummary", () => {
	test("adds the time zone to a reading", () => {
		expect(scheduleSummary("0 3 * * *", "Europe/Berlin")).toBe("Every day at 03:00 (Europe/Berlin)");
		expect(scheduleSummary("0 3 * * *", "")).toBe("Every day at 03:00 (UTC)");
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

describe("timeZoneError", () => {
	test("accepts empty and known zones only", () => {
		expect(timeZoneError("", ["UTC"])).toBeNull();
		expect(timeZoneError("UTC", ["UTC"])).toBeNull();
		expect(timeZoneError("Mars/Base", ["UTC"])).not.toBeNull();
	});
});
