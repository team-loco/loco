import { describe, expect, test } from "bun:test";

import { mergeMarkers } from "./chartMarkers";

const label = { charPx: 6, pad: 4, offset: 2 };
const spot = (x: number, text: string, count = 1, tip = text) => ({ x, label: text, count, tip });

describe("mergeMarkers", () => {
	test("keeps markers whose labels fit apart", () => {
		const spots = [spot(10, "v1"), spot(100, "v2")];
		expect(mergeMarkers(spots, 0, 1000, label)).toEqual(spots);
	});

	test("merges markers whose labels would overlap into a count that tips each one", () => {
		expect(mergeMarkers([spot(100, "v1.4.2"), spot(60, "v1.4.1"), spot(300, "v1.5.0")], 0, 1000, label)).toEqual([
			spot(60, "2 deploys", 2, "v1.4.1\n\nv1.4.2"),
			spot(300, "v1.5.0"),
		]);
	});

	test("adds up the deployments of merged buckets and chains the merge", () => {
		expect(mergeMarkers([spot(10, "3 deploys", 3), spot(30, "v2"), spot(60, "v3")], 0, 1000, label)).toEqual([
			spot(10, "5 deploys", 5, "3 deploys\n\nv2\n\nv3"),
		]);
	});

	test("treats a label near the right edge as running left of its line", () => {
		expect(mergeMarkers([spot(960, "v1.4.2"), spot(990, "v1.4.3")], 0, 1000, label)).toEqual([
			spot(960, "2 deploys", 2, "v1.4.2\n\nv1.4.3"),
		]);
		expect(mergeMarkers([spot(700, "v1.4.2"), spot(990, "v1.4.3")], 0, 1000, label)).toHaveLength(2);
	});

	test("rechecks the earlier marker once a merge widens the label", () => {
		expect(mergeMarkers([spot(800, "v1"), spot(850, "v2"), spot(860, "v3")], 0, 1000, label)).toEqual([
			spot(800, "3 deploys", 3, "v1\n\nv2\n\nv3"),
		]);
	});
});
