import { describe, expect, test } from "bun:test";

import { coreLevels, nearestLevel } from "./volume-core";

describe("coreLevels", () => {
	test("keeps every reading of a volume that only grew", () => {
		expect(coreLevels([1, 2, 5])).toEqual([1, 2, 5]);
	});

	test("drops what was deleted from the layers under it", () => {
		expect(coreLevels([4, 6, 3, 5])).toEqual([3, 3, 3, 5]);
	});
});

describe("nearestLevel", () => {
	test("picks the level closest to the value, the later of two as close", () => {
		expect(nearestLevel([1, 4, 9], 5)).toBe(1);
		expect(nearestLevel([2, 4], 3)).toBe(1);
		expect(nearestLevel([3, 3], 0)).toBe(1);
	});
});
