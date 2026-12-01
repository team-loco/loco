import { describe, expect, test } from "bun:test";

import { describeSchedule, scheduleError } from "./cron";

describe("describeSchedule", () => {
	test("reads a schedule in words on a 24-hour clock", () => {
		expect(describeSchedule("*/10 * * * *")).toBe("Every 10 minutes");
		expect(describeSchedule("30 15 * * *")).toBe("At 15:30");
	});

	test("returns text it cannot read, or the API would refuse, as written", () => {
		expect(describeSchedule(" 0 3 * * ")).toBe("0 3 * *");
		expect(describeSchedule("0 0 3 * * *")).toBe("0 0 3 * * *");
		expect(describeSchedule("@sometimes")).toBe("@sometimes");
		expect(describeSchedule("")).toBe("");
	});
});

describe("scheduleError", () => {
	test("accepts five fields and macros", () => {
		expect(scheduleError("0 3 * * *")).toBeNull();
		expect(scheduleError("@weekly")).toBeNull();
	});

	test("names what is missing or malformed", () => {
		expect(scheduleError("")).toBe("Enter a schedule.");
		expect(scheduleError("0 3 * *")).toContain("five fields");
		expect(scheduleError("0 0 3 * * *")).toContain("five fields");
	});
});
