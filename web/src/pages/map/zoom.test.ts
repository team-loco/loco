import { expect, test } from "bun:test";

import { openingZoom } from "./zoom";

const map = (width: number, height: number) => ({ x: 0, y: 0, width, height });

test("a map opens whole when its names stay at least 8px", () => {
	expect(openingZoom(map(1500, 500), 1200, 600)).toBe(0.8);
	expect(openingZoom(map(800, 1012), 1200, 600)).toBeCloseTo(8 / 13.5);
	expect(openingZoom(map(800, 400), 1200, 600)).toBe(1);
});

test("a bigger map opens with its names at least 11px, or as far as its width allows", () => {
	expect(openingZoom(map(3000, 500), 1200, 600)).toBe(11 / 13.5);
	expect(openingZoom(map(800, 2000), 1200, 600)).toBe(1);
	expect(openingZoom(map(1300, 2000), 1200, 600)).toBeCloseTo(12 / 13);
});
