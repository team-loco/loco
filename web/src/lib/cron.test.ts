import { describe, expect, test } from "bun:test";

import { describeSchedule } from "./cron";

describe("describeSchedule", () => {
	test("reads the schedules the console uses on a 24-hour clock", () => {
		expect(describeSchedule("* * * * *")).toBe("Every minute");
		expect(describeSchedule("*/5 * * * *")).toBe("Every 5 minutes");
		expect(describeSchedule("*/10 * * * *")).toBe("Every 10 minutes");
		expect(describeSchedule("15 * * * *")).toBe("At 15 minutes past the hour");
		expect(describeSchedule("0 */6 * * *")).toBe("On the hour, every 6 hours");
		expect(describeSchedule("0 2 * * *")).toBe("At 02:00");
		expect(describeSchedule("30 3 * * *")).toBe("At 03:30");
		expect(describeSchedule("0 9 * * 1-5")).toBe("At 09:00, Monday through Friday");
		expect(describeSchedule("0 9 * * 1,3")).toBe("At 09:00, only on Monday and Wednesday");
		expect(describeSchedule("0 4 15 * *")).toBe("At 04:00, on day 15 of the month");
	});

	test("reads macros", () => {
		expect(describeSchedule("@daily")).toBe("At 00:00");
		expect(describeSchedule("@weekly")).toBe("At 00:00, only on Sunday");
	});

	test("returns text it cannot read as written", () => {
		expect(describeSchedule(" 0 3 * * ")).toBe("0 3 * *");
		expect(describeSchedule("@sometimes")).toBe("@sometimes");
		expect(describeSchedule("")).toBe("");
	});
});
