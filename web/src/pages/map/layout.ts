import ELK, { type ElkNode } from "elkjs/lib/elk-api.js";
import workerUrl from "elkjs/lib/elk-worker.min.js" with { type: "file" };

import { laidOut } from "./arrange";
import { CARD_SIZE, COLUMN_GAP, ROW_GAP, lineKey, type Line, type MapLayout, type Point } from "./geometry";
import { compare, type Link } from "./route";

/** Columns the grid of unconnected boxes has at least. */
const GRID_COLUMNS = 4;

/**
 * ELK in a worker of its own, off the main thread: hundreds of boxes take seconds. The library says nothing when the
 * worker fails, so `failed` does.
 */
function start() {
	const worker = new Worker(workerUrl);
	const failed = new Promise<never>((_, reject) => {
		worker.addEventListener("error", () => {
			started = undefined;
			worker.terminate();
			reject(new Error("The layout worker stopped"));
		});
	});
	return { elk: new ELK({ workerFactory: () => worker }), failed };
}

let started: ReturnType<typeof start> | undefined;

async function inWorker(input: ElkNode) {
	const { elk, failed } = (started ??= start());
	return await Promise.race([elk.layout(input), failed]);
}

interface Box {
	id: string;
	name: string;
	/** The Internet calls it, so it goes first in the grid, next to the Internet's box. */
	public: boolean;
}

const names = new Intl.Collator(undefined, { numeric: true });

/** Whose ELK place each box takes: boxes with the same lines in one column go down it in the order given. */
function places(ids: readonly string[], links: readonly Link[], at: (id: string) => Point): Map<string, string> {
	const reads = Map.groupBy(links, (link) => link.from);
	const readers = Map.groupBy(links, (link) => link.to);
	const alike = Map.groupBy(ids, (id) =>
		JSON.stringify([
			at(id).x,
			(reads.get(id) ?? []).map((link) => link.to).toSorted(compare),
			(readers.get(id) ?? []).map((link) => link.from).toSorted(compare),
		]),
	);
	return new Map(
		[...alike.values()].flatMap((group) => {
			const down = group.toSorted((a, b) => at(a).y - at(b).y);
			return group.map((id, i) => [id, down[i]!] as const);
		}),
	);
}

const whole = ({ x, y }: Point): Point => ({ x: Math.round(x), y: Math.round(y) });

/**
 * ELK's columns for the connected boxes and its lines between them, and the room they take with a margin around them.
 * Each line leaves its box from a place of its own, and the lines into a box share one. ELK places by the order it is
 * given, so the boxes and lines come in the order of their names.
 */
async function connect(ids: readonly string[], links: readonly Link[]) {
	const { width, height, margin } = CARD_SIZE;
	const out = (link: Link) => `${link.from}>${link.to}`;
	const into = (id: string) => `${id}<`;
	const side = (id: string, port: "EAST" | "WEST") => ({ id, layoutOptions: { "elk.port.side": port } });
	const leaving = Map.groupBy(links, (link) => link.from);
	const read = new Set(links.map((link) => link.to));
	const input: ElkNode = {
		id: "map",
		layoutOptions: {
			"elk.algorithm": "layered",
			"elk.direction": "RIGHT",
			"elk.edgeRouting": "ORTHOGONAL",
			"elk.padding": `[top=${String(margin)},left=${String(margin)},bottom=${String(margin)},right=${String(margin)}]`,
			"elk.spacing.nodeNode": String(ROW_GAP),
			"elk.spacing.componentComponent": String(ROW_GAP),
			"elk.spacing.edgeNode": "20",
			"elk.spacing.edgeEdge": "12",
			"elk.layered.spacing.nodeNodeBetweenLayers": "64",
			"elk.layered.spacing.edgeNodeBetweenLayers": "20",
			"elk.layered.spacing.edgeEdgeBetweenLayers": "12",
		},
		children: ids.map((id) => ({
			id,
			width,
			height,
			layoutOptions: { "elk.portConstraints": "FIXED_SIDE" },
			ports: [
				...(leaving.get(id) ?? []).map((link) => side(out(link), "EAST")),
				...(read.has(id) ? [side(into(id), "WEST")] : []),
			],
		})),
		edges: links.map((link) => ({ id: lineKey(link.from, link.to), sources: [out(link)], targets: [into(link.to)] })),
	};
	const graph = await inWorker(input);
	const at = new Map(graph.children!.map((node) => [node.id, { x: node.x!, y: node.y! }]));
	const place = places(ids, links, (id) => at.get(id)!);
	const drawn = new Map(
		graph.edges!.map(({ id, sections }): [string, Line] => {
			const { startPoint, bendPoints = [], endPoint } = sections![0]!;
			return [id, [startPoint, ...bendPoints, endPoint].map(whole)];
		}),
	);
	return {
		positions: new Map(ids.map((id) => [id, whole(at.get(place.get(id)!)!)])),
		lines: new Map(
			links.map(({ from, to }) => [lineKey(from, to), drawn.get(lineKey(place.get(from)!, place.get(to)!))!]),
		),
		width: graph.width!,
		height: graph.height!,
	};
}

/**
 * Referring boxes sit left of what they read, placed by ELK; boxes with no line fill a grid underneath, the public
 * ones first. The result depends on the boxes' names and the lines between them, not on their order or IDs.
 */
export async function layoutMap(boxes: readonly Box[], links: readonly Link[]): Promise<MapLayout> {
	const { width, height, margin } = CARD_SIZE;
	// Names are unique in a workspace; two that sort alike, such as "a1" and "a01", go by their characters.
	const named = boxes.toSorted((a, b) => names.compare(a.name, b.name) || compare(a.name, b.name));
	const rank = new Map(named.map(({ id }, i) => [id, i]));
	const ordered = links.toSorted((a, b) => rank.get(a.from)! - rank.get(b.from)! || rank.get(a.to)! - rank.get(b.to)!);
	const linked = new Set(ordered.flatMap(({ from, to }) => [from, to]));
	const connected = named.flatMap(({ id }) => (linked.has(id) ? [id] : []));
	const drawn =
		connected.length === 0
			? { positions: new Map<string, Point>(), lines: new Map<string, Line>(), width: 0, height: 0 }
			: await connect(connected, ordered);

	const loose = named
		.filter(({ id }) => !linked.has(id))
		.toSorted((a, b) => Number(b.public) - Number(a.public))
		.map(({ id }) => id);
	const fitting = Math.floor((drawn.width - 2 * margin + ROW_GAP) / (width + ROW_GAP));
	const across = Math.min(loose.length, Math.max(GRID_COLUMNS, fitting));
	const gridWidth = across === 0 ? 0 : across * (width + ROW_GAP) - ROW_GAP + 2 * margin;
	const total = Math.max(drawn.width, gridWidth);
	// The narrower of the drawing and the grid sits in the middle of the other.
	const shift = Math.round((total - drawn.width) / 2);
	const centred = ({ x, y }: Point): Point => ({ x: x + shift, y });
	const positions = new Map([...drawn.positions].map(([id, at]) => [id, centred(at)]));
	const top = connected.length === 0 ? margin : drawn.height - margin + COLUMN_GAP / 2;
	loose.forEach((id, i) => {
		const x = (total - gridWidth) / 2 + margin + (i % across) * (width + ROW_GAP);
		positions.set(id, whole({ x, y: top + Math.floor(i / across) * (height + ROW_GAP) }));
	});
	return laidOut(positions, new Map([...drawn.lines].map(([key, line]) => [key, line.map(centred)])));
}
