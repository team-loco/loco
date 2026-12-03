import { describe, expect, test } from "bun:test";

import { buildSchedule, parseSchedule } from "./job-schedule";

describe("parseSchedule", () => {
	test("reads each preset's expression", () => {
		expect(parseSchedule("*/10 * * * *")).toMatchObject({ preset: "every", every: "10" });
		expect(parseSchedule("5 * * * *")).toMatchObject({ preset: "hourly", minute: "5" });
		expect(parseSchedule("0 2 * * *")).toMatchObject({ preset: "daily", time: "02:00" });
		expect(parseSchedule("30 14 * * 5")).toMatchObject({ preset: "weekly", time: "14:30", day: "5" });
	});

	test("treats any other expression as custom", () => {
		expect(parseSchedule("0 9 * * 1-5").preset).toBe("custom");
		expect(parseSchedule("@daily").preset).toBe("custom");
	});
});

describe("buildSchedule", () => {
	test("round-trips the presets", () => {
		for (const expr of ["", "*/10 * * * *", "5 * * * *", "0 2 * * *", "30 14 * * 5"]) {
			expect(buildSchedule(parseSchedule(expr))).toBe(expr);
		}
	});

	test("leaves custom to the expression field", () => {
		expect(buildSchedule(parseSchedule("0 9 * * 1-5"))).toBeUndefined();
	});
});
