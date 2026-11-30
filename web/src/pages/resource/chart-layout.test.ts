import { describe, expect, test } from "bun:test";

import { chartMax, limitLabelX } from "./chart-layout";

describe("chartMax", () => {
	test("leaves room above the limit", () => {
		expect(chartMax(0.4, 1, 1)).toBe(1.25);
		expect(chartMax(1, 100, 100)).toBe(125);
		expect(chartMax(8, 256, 256)).toBe(320);
		expect(chartMax(0.1, 2048, 2048)).toBe(2560);
	});

	test("expands for older limits only when they need more space", () => {
		expect(chartMax(20, 100, 110)).toBe(125);
		expect(chartMax(20, 100, 200)).toBeGreaterThan(200);
	});

	test("rises to the peak when it passes the limit", () => {
		expect(chartMax(3, 1, 1)).toBeGreaterThan(3);
		expect(chartMax(300, 100, 100) / 100).toBe(chartMax(768, 256, 256) / 256);
		expect(chartMax(0, 0, 0)).toBeGreaterThan(0);
	});
});

describe("limitLabelX", () => {
	test("moves past a marker line that would cross the label", () => {
		expect(limitLabelX(40, 100, [20, 300], 400)).toBe(40);
		expect(limitLabelX(40, 100, [90, 300], 400)).toBe(95);
	});
});
