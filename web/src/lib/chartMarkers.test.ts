import { describe, expect, test } from "bun:test";

import { deploysLabel, mergeMarkers } from "./chartMarkers";

const label = { charPx: 6, pad: 4, offset: 2 };
const spot = (x: number, text: string, count = 1) => ({ x, label: text, count });

describe("mergeMarkers", () => {
	test("keeps markers whose labels fit apart", () => {
		const spots = [spot(10, "v1"), spot(100, "v2")];
		expect(mergeMarkers(spots, 0, 1000, label)).toEqual(spots);
	});

	test("merges markers whose labels would overlap into a count", () => {
		expect(mergeMarkers([spot(100, "v1.4.2"), spot(60, "v1.4.1"), spot(300, "v1.5.0")], 0, 1000, label)).toEqual([
			spot(60, "2 deploys", 2),
			spot(300, "v1.5.0"),
		]);
	});

	test("adds up the deployments of merged buckets and chains the merge", () => {
		expect(mergeMarkers([spot(10, "3 deploys", 3), spot(30, "v2"), spot(60, "v3")], 0, 1000, label)).toEqual([
			spot(10, "5 deploys", 5),
		]);
	});

	test("treats a label near the right edge as running left of its line", () => {
		const spots = [spot(960, "v1.4.2"), spot(990, "v1.4.3")];
		expect(mergeMarkers(spots, 0, 1000, label)).toEqual([spot(960, "2 deploys", 2)]);
		expect(mergeMarkers([spot(700, "v1.4.2"), spot(990, "v1.4.3")], 0, 1000, label)).toHaveLength(2);
	});
});

describe("deploysLabel", () => {
	test("counts the deployments", () => {
		expect(deploysLabel(3)).toBe("3 deploys");
	});
});
