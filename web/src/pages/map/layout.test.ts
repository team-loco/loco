import { describe, expect, test } from "bun:test";

import { CARD_SIZE, PILL_SIZE, fitZoom, lineKey, type MapLayout, type MapSize, type Point } from "./geometry";
import { layoutMap as place } from "./layout";

/** A layout of boxes each named after its id. */
const layoutMap = (ids: readonly string[], links: readonly Link[], size: MapSize) =>
	place(
		ids.map((id) => ({ id, name: id, public: false })),
		links,
		size,
	);

interface Link {
	from: string;
	to: string;
}

const link = (from: string, to: string): Link => ({ from, to });

/** A repeatable stream of whole numbers below n. */
function random(seed: number) {
	let state = seed;
	return (n: number) => {
		state = (state * 48_271) % 2_147_483_647;
		return state % n;
	};
}

function anyGraph(seed: number, boxes: number, lines: number) {
	const next = random(seed);
	const ids = Array.from({ length: boxes }, (_, i) => `r${String(i)}`);
	const links = new Map<string, Link>();
	for (let i = 0; i < lines; i++) {
		const [from, to] = [ids[next(boxes)]!, ids[next(boxes)]!];
		links.set(lineKey(from, to), link(from, to));
	}
	return { ids, links: [...links.values()] };
}

const SCENE = {
	ids: ["cleanup", "web", "worker", "api", "auth", "postgres", "media"],
	links: [
		link("cleanup", "postgres"),
		link("web", "api"),
		link("web", "auth"),
		link("worker", "api"),
		link("worker", "postgres"),
		link("worker", "media"),
		link("api", "auth"),
		link("api", "postgres"),
		link("api", "media"),
		link("auth", "postgres"),
	],
};
const readers = Array.from({ length: 30 }, (_, i) => `s${String(i)}`);
const GRAPHS = {
	scene: SCENE,
	unlinked: { ids: ["a", "b"], links: [] },
	cycle: { ids: ["a", "b", "c", "d"], links: [link("a", "b"), link("b", "c"), link("c", "a"), link("c", "d")] },
	pair: { ids: ["a", "b"], links: [link("a", "b"), link("b", "a")] },
	shared: { ids: ["db", ...readers], links: readers.map((id) => link(id, "db")) },
	sparse: anyGraph(7, 40, 30),
	tangled: anyGraph(11, 40, 90),
	large: anyGraph(5, 320, 320),
};

function overlapping({ positions }: MapLayout, { width, height }: MapSize) {
	const boxes = [...positions];
	return boxes.flatMap(([id, a], i) =>
		boxes
			.slice(i + 1)
			.filter(([, b]) => Math.abs(a.x - b.x) < width && Math.abs(a.y - b.y) < height)
			.map(([other]) => `${id} ${other}`),
	);
}

const along = (a: number, b: number, c: number, d: number, t: number) =>
	(1 - t) ** 3 * a + 3 * (1 - t) ** 2 * t * b + 3 * (1 - t) * t ** 2 * c + t ** 3 * d;

/** The boxes each line passes behind, its own two ends left out. */
function crossed({ positions, lines }: MapLayout, links: readonly Link[], { width, height }: MapSize) {
	return links.flatMap(({ from, to }) => {
		const samples = lines.get(lineKey(from, to))!.flatMap(([a, b, c, d]) =>
			Array.from({ length: 41 }, (_, i): Point => {
				const t = i / 40;
				return { x: along(a.x, b.x, c.x, d.x, t), y: along(a.y, b.y, c.y, d.y, t) };
			}),
		);
		return [...positions]
			.filter(([id]) => id !== from && id !== to)
			.filter(([, box]) =>
				samples.some(({ x, y }) => x > box.x && x < box.x + width && y > box.y && y < box.y + height),
			)
			.map(([id]) => `${from} ${to} behind ${id}`);
	});
}

describe.each([
	["cards", CARD_SIZE],
	["pills", PILL_SIZE],
])("%s", (_name, size) => {
	test.each(Object.entries(GRAPHS))("%s: no box overlaps and no line passes behind another box", (_, graph) => {
		const result = layoutMap(graph.ids, graph.links, size);
		expect(result.positions.size).toBe(graph.ids.length);
		expect(result.lines.size).toBe(graph.links.length);
		expect(overlapping(result, size)).toEqual([]);
		expect(crossed(result, graph.links, size)).toEqual([]);
		for (const { x, y } of result.positions.values()) {
			expect(x).toBeGreaterThanOrEqual(0);
			expect(y).toBeGreaterThanOrEqual(0);
			expect(x + size.width).toBeLessThanOrEqual(result.width);
			expect(y + size.height).toBeLessThanOrEqual(result.height);
		}
	});
});

test("the order boxes and lines come in does not move anything", () => {
	for (const { ids, links } of [SCENE, GRAPHS.tangled])
		expect(layoutMap(ids.toReversed(), links.toReversed(), CARD_SIZE)).toEqual(layoutMap(ids, links, CARD_SIZE));
});

test("a box sits left of what it reads", () => {
	const { positions } = layoutMap(SCENE.ids, SCENE.links, CARD_SIZE);
	for (const { from, to } of SCENE.links) expect(positions.get(from)!.x).toBeLessThan(positions.get(to)!.x);
});

test("boxes with no line wrap into rows under the connected ones", () => {
	const loose = Array.from({ length: 10 }, (_, i) => `x${String(i)}`);
	const { positions } = layoutMap(["a", "b", ...loose], [link("a", "b")], CARD_SIZE);
	const rows = new Set(loose.map((id) => positions.get(id)!.y));
	expect(rows.size).toBe(3);
	expect(Math.min(...rows)).toBeGreaterThan(positions.get("a")!.y + CARD_SIZE.height);
});

test("a public box with no line takes the first place in the grid, whatever its name", () => {
	const boxes = ["api", "cache", "web"].map((name) => ({ id: name, name, public: name === "web" }));
	const { positions } = place(boxes, [], CARD_SIZE);
	const xs = ["web", "api", "cache"].map((id) => positions.get(id)!.x);
	expect(xs).toEqual(xs.toSorted((p, q) => p - q));
	expect(new Set(xs).size).toBe(3);
});

test("a public flag on connected boxes moves none of them", () => {
	const flagged = SCENE.ids.map((id) => ({ id, name: id, public: true }));
	expect(place(flagged, SCENE.links, CARD_SIZE)).toEqual(layoutMap(SCENE.ids, SCENE.links, CARD_SIZE));
});

test("line ends on one side of a box are apart and in the order of where they go", () => {
	const { lines } = layoutMap(SCENE.ids, SCENE.links, CARD_SIZE);
	const firsts = ["api", "media", "postgres"].map((to) => lines.get(lineKey("worker", to))![0]!);
	const byStart = firsts.toSorted((a, b) => a[0].y - b[0].y);
	expect(new Set(firsts.map(([start]) => start.y)).size).toBe(3);
	expect(byStart).toEqual(firsts.toSorted((a, b) => a[3].y - b[3].y));
});

test("fitting scales a graph down to the tighter side and never up", () => {
	const layout = { x: 0, y: 0, width: 1000, height: 500 };
	expect(fitZoom(layout, 500)).toBe(0.5);
	expect(fitZoom(layout, 800, 100)).toBe(0.2);
	expect(fitZoom(layout, 2000, 2000)).toBe(1);
});

test("boxes with the same lines go down their column by name, numbers read as numbers", () => {
	const { positions } = layoutMap(GRAPHS.shared.ids, GRAPHS.shared.links, CARD_SIZE);
	const down = readers.toSorted((a, b) => positions.get(a)!.y - positions.get(b)!.y);
	expect(down).toEqual(readers);
});

test("a box read by many takes one arrowhead and a wider gap before it", () => {
	const { positions, lines } = layoutMap(GRAPHS.shared.ids, GRAPHS.shared.links, CARD_SIZE);
	const ends = readers.map((id) => lines.get(lineKey(id, "db"))!.at(-1)![3]);
	expect(new Set(ends.map((end) => `${String(end.x)},${String(end.y)}`)).size).toBe(1);
	expect(positions.get("db")!.x - positions.get("s0")!.x - CARD_SIZE.width).toBe(CARD_SIZE.ranksep * 2);
});

test("every line stays a margin inside the top and bottom", () => {
	for (const { ids, links } of Object.values(GRAPHS)) {
		const { lines, height } = layoutMap(ids, links, CARD_SIZE);
		for (const { y } of [...lines.values()].flat(2)) {
			expect(y).toBeGreaterThanOrEqual(CARD_SIZE.margin - 0.001);
			expect(y).toBeLessThanOrEqual(height - CARD_SIZE.margin + 0.001);
		}
	}
});
