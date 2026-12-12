import { describe, expect, test } from "bun:test";

import { chapterAt, chapterFill, TOUR } from "./tour-chapters";

const [, scale, observe, rollback] = TOUR.chapters;

describe("chapterAt", () => {
	test("names the chapter whose start the time has reached", () => {
		expect(chapterAt(0)).toBe(0);
		expect(chapterAt(scale.start - 1)).toBe(0);
		expect(chapterAt(scale.start)).toBe(1);
		expect(chapterAt(observe.start + 5)).toBe(2);
		expect(chapterAt(TOUR.duration)).toBe(3);
	});

	test("counts a frame just before a start as that chapter", () => {
		expect(chapterAt(rollback.start - 0.04)).toBe(3);
		expect(chapterAt(rollback.start - 0.2)).toBe(2);
	});
});

describe("chapterFill", () => {
	test("fills earlier chapters, empties later ones and measures the current one", () => {
		const time = scale.start + (observe.start - scale.start) / 2;
		expect(chapterFill(time, 0, TOUR.duration)).toBe(1);
		expect(chapterFill(time, 1, TOUR.duration)).toBeCloseTo(0.5);
		expect(chapterFill(time, 2, TOUR.duration)).toBe(0);
	});

	test("measures the last chapter against the recording's length", () => {
		const time = rollback.start + (TOUR.duration - rollback.start) / 4;
		expect(chapterFill(time, 3, TOUR.duration)).toBeCloseTo(0.25);
		expect(chapterFill(TOUR.duration + 10, 3, TOUR.duration)).toBe(1);
	});
});
