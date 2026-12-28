import type { LineKind } from "@/lib/routes";

import { hold, relink, withBox } from "./arrange";
import { join, lineKey, type MapLayout, type Point } from "./geometry";
import { INTERNET } from "./graph";
import { compare, type Link } from "./route";

/** Where the Internet's box stands: left of every box, level with the public ones. */
function internetPlace({ positions, size }: MapLayout, publicIds: readonly string[]): Point | undefined {
	const level = publicIds.flatMap((id) => positions.get(id)?.y ?? []);
	if (level.length === 0) return undefined;
	const left = Math.min(...[...positions.values()].map(({ x }) => x));
	return { x: left - size.width - size.ranksep, y: level.reduce((sum, y) => sum + y, 0) / level.length };
}

/** The latest traffic maps by what they were routed from: a drag redraws the map on every pointer move. */
const recent = new Map<string, MapLayout>();
const KEPT = 2;

function routed(layout: MapLayout, links: readonly Link[]): MapLayout {
	const key = JSON.stringify([
		layout.size.width,
		[...layout.positions].toSorted(([a], [b]) => compare(a, b)),
		links.map(({ from, to }) => lineKey(from, to)),
	]);
	const known = recent.get(key);
	if (known !== undefined) return known;
	const made = relink(layout, links);
	recent.set(key, made);
	if (recent.size > KEPT) recent.delete(recent.keys().next().value!);
	return made;
}

/**
 * The map drawn with one kind of line. Its area holds the lines of both kinds, so changing the kind moves nothing,
 * unless a resource is public: only the traffic map has the Internet's box and room for it. `held` is the box
 * being dragged.
 */
export function drawnMap({
	resting,
	held,
	references,
	traffic,
	publicIds,
	kind,
}: {
	resting: MapLayout;
	held: { id: string; at: Point } | null;
	references: readonly Link[];
	traffic: readonly Link[];
	publicIds: readonly string[];
	kind: LineKind;
}): MapLayout {
	const holding = (layout: MapLayout, links: readonly Link[]) =>
		held === null ? layout : hold(layout, held.id, held.at, links);
	const variables = holding(resting, references);
	const internet = internetPlace(resting, publicIds);
	if (internet !== undefined && kind === "variables") return variables;
	const boxes = internet === undefined ? resting : withBox(resting, INTERNET, internet);
	const called = holding(routed(boxes, traffic), traffic);
	return { ...(kind === "variables" ? variables : called), ...join(variables, called) };
}
