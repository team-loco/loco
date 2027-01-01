import { describe, expect, test } from "bun:test";

import { arrange, shrink } from "./arrange";
import { CARD_SIZE, PILL_SIZE, fitZoom, lineKey, type MapLayout, type MapSize } from "./geometry";
import { layoutMap as place } from "./layout";
import { crosses } from "./route";

/** A layout of boxes each named after its id. */
const layoutMap = async (ids: readonly string[], links: readonly Link[], size: MapSize = CARD_SIZE) => {
	const full = await place(
		ids.map((id) => ({ id, name: id, public: false })),
		links,
	);
	return size === CARD_SIZE ? full : shrink(full, size);
};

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
/** An app of 14 resources and 24 lines: shared stores, and two boxes that read each other. */
const APP_READS = {
	s14: ["s01", "s05", "s03", "s06"],
	s01: ["s09", "s07", "s10", "s03"],
	s02: ["s07", "s01", "s05"],
	s05: ["s09", "s13", "s02"],
	s10: ["s05"],
	s03: ["s04"],
	s08: ["s07", "s13", "s06"],
	s12: ["s14", "s01", "s05"],
	s11: ["s09", "s03"],
};
const APP = {
	ids: Array.from({ length: 14 }, (_, i) => `s${String(i + 1).padStart(2, "0")}`),
	links: Object.entries(APP_READS).flatMap(([from, tos]) => tos.map((to) => link(from, to))),
};
const readers = Array.from({ length: 30 }, (_, i) => `s${String(i)}`);
const GRAPHS = {
	scene: SCENE,
	app: APP,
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

/** The boxes each line passes behind, its own two ends left out. */
const crossed = ({ positions, lines }: MapLayout, links: readonly Link[], size: MapSize) =>
	links.flatMap(({ from, to }) =>
		[...positions]
			.filter(([id]) => id !== from && id !== to)
			.filter(([, box]) => crosses(lines.get(lineKey(from, to))!, box, size))
			.map(([id]) => `${from} ${to} behind ${id}`),
	);

describe.each([
	["cards", CARD_SIZE],
	["pills", PILL_SIZE],
])("%s", (_name, size) => {
	test.each(Object.entries(GRAPHS))("%s: no box overlaps and no line passes behind another box", async (_, graph) => {
		const result = await layoutMap(graph.ids, graph.links, size);
		expect(result.positions.size).toBe(graph.ids.length);
		expect(result.lines.size).toBe(graph.links.length);
		expect(overlapping(result, size)).toEqual([]);
		expect(crossed(result, graph.links, size)).toEqual([]);
		for (const { x, y } of result.positions.values()) {
			expect(x).toBeGreaterThanOrEqual(result.x);
			expect(y).toBeGreaterThanOrEqual(result.y);
			expect(x + size.width).toBeLessThanOrEqual(result.x + result.width);
			expect(y + size.height).toBeLessThanOrEqual(result.y + result.height);
		}
	});
});

test("the order boxes and lines come in does not move anything", async () => {
	for (const { ids, links } of [SCENE, GRAPHS.tangled])
		expect(await layoutMap(ids.toReversed(), links.toReversed())).toEqual(await layoutMap(ids, links));
});

/** The app's picture by name, each box under the ID `idOf` gives it, with one box moved when `moved` is given. */
async function pictureUnder(idOf: (name: string) => string, moved?: string) {
	const links = APP.links.map(({ from, to }) => link(idOf(from), idOf(to)));
	const automatic = await place(
		APP.ids.map((name) => ({ id: idOf(name), name, public: false })),
		links,
	);
	const layout =
		moved === undefined ? automatic : arrange(automatic, new Map([[idOf(moved), { x: 0, y: -300 }]]), links);
	return {
		positions: APP.ids.map((name) => layout.positions.get(idOf(name))),
		lines: APP.links.map(({ from, to }) => layout.lines.get(lineKey(idOf(from), idOf(to)))),
	};
}

test.each([undefined, "s05"])("resource IDs don't change the picture, with %p moved", async (moved) => {
	// IDs that sort the other way round than the names.
	const renamed = (name: string) => `k${String(100 - APP.ids.indexOf(name))}`;
	expect(await pictureUnder(renamed, moved)).toEqual(await pictureUnder((name) => name, moved));
});

test("a box sits left of what it reads", async () => {
	const { positions } = await layoutMap(SCENE.ids, SCENE.links);
	for (const { from, to } of SCENE.links) expect(positions.get(from)!.x).toBeLessThan(positions.get(to)!.x);
});

test("boxes with no line wrap into rows under the connected ones", async () => {
	const loose = Array.from({ length: 10 }, (_, i) => `x${String(i)}`);
	const { positions } = await layoutMap(["a", "b", ...loose], [link("a", "b")]);
	const rows = new Set(loose.map((id) => positions.get(id)!.y));
	expect(rows.size).toBe(3);
	expect(Math.min(...rows)).toBeGreaterThan(positions.get("a")!.y + CARD_SIZE.height);
});

test("a public box with no line takes the first place in the grid, whatever its name", async () => {
	const boxes = ["api", "cache", "web"].map((name) => ({ id: name, name, public: name === "web" }));
	const { positions } = await place(boxes, []);
	const xs = ["web", "api", "cache"].map((id) => positions.get(id)!.x);
	expect(xs).toEqual(xs.toSorted((p, q) => p - q));
	expect(new Set(xs).size).toBe(3);
});

test("a public flag on connected boxes moves none of them", async () => {
	const flagged = SCENE.ids.map((id) => ({ id, name: id, public: true }));
	expect(await place(flagged, SCENE.links)).toEqual(await layoutMap(SCENE.ids, SCENE.links));
});

test("fitting scales a graph down to the tighter side and never up", () => {
	const layout = { x: 0, y: 0, width: 1000, height: 500 };
	expect(fitZoom(layout, 500)).toBe(0.5);
	expect(fitZoom(layout, 800, 100)).toBe(0.2);
	expect(fitZoom(layout, 2000, 2000)).toBe(1);
});

test("boxes with the same lines go down their column by name, numbers read as numbers", async () => {
	const { positions } = await layoutMap(GRAPHS.shared.ids, GRAPHS.shared.links);
	const down = readers.toSorted((a, b) => positions.get(a)!.y - positions.get(b)!.y);
	expect(down).toEqual(readers);
});

test("a box read by many takes one arrowhead", async () => {
	const { lines } = await layoutMap(GRAPHS.shared.ids, GRAPHS.shared.links);
	const ends = readers.map((id) => lines.get(lineKey(id, "db"))!.at(-1)!);
	expect(new Set(ends.map((end) => `${String(end.x)},${String(end.y)}`)).size).toBe(1);
});

test("every line stays a margin inside the top and bottom", async () => {
	for (const { ids, links } of Object.values(GRAPHS)) {
		const { lines, y: top, height } = await layoutMap(ids, links);
		for (const { y } of [...lines.values()].flat()) {
			expect(y).toBeGreaterThanOrEqual(top + CARD_SIZE.margin - 0.001);
			expect(y).toBeLessThanOrEqual(top + height - CARD_SIZE.margin + 0.001);
		}
	}
});
