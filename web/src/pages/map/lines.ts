import type { LineKind } from "@/lib/routes";

import { freePlace, hold, relink, withBox, withoutBox } from "./arrange";
import { COLUMN_GAP, join, lineKey, type MapLayout, type Point } from "./geometry";
import { INTERNET } from "./graph";
import { compare, type Link } from "./route";

/**
 * The map with the Internet's box: left of every box's automatic place, level with the public ones, or beside it when a
 * placed box is there. Moving a box doesn't move it.
 */
export function withInternet(layout: MapLayout, automatic: MapLayout, publicIds: readonly string[]): MapLayout {
	const { positions, size } = automatic;
	const level = publicIds.flatMap((id) => positions.get(id)?.y ?? []);
	if (level.length === 0) return layout;
	const left = Math.min(...[...positions.values()].map(({ x }) => x));
	const at = {
		x: left - size.width - COLUMN_GAP,
		y: Math.round(level.reduce((sum, y) => sum + y, 0) / level.length),
	};
	return withBox(layout, INTERNET, layout === automatic ? at : freePlace(at, [...layout.positions.values()]));
}

/** The latest traffic maps by what they were routed from: a drag redraws the map on every pointer move. */
const recent = new Map<string, MapLayout>();
const KEPT = 2;

function routed(layout: MapLayout, links: readonly Link[]): MapLayout {
	const key = JSON.stringify([
		layout.size.width,
		[...layout.positions].toSorted(([a], [b]) => compare(a, b)),
		links.map(({ from, to }) => [lineKey(from, to), layout.drawing.lines.get(lineKey(from, to))]),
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
	kind,
}: {
	resting: MapLayout;
	held: { id: string; at: Point } | null;
	references: readonly Link[];
	traffic: readonly Link[];
	kind: LineKind;
}): MapLayout {
	const holding = (layout: MapLayout, links: readonly Link[]) =>
		held === null ? layout : hold(layout, held.id, held.at, links);
	const internet = resting.positions.has(INTERNET);
	const variables = holding(internet ? withoutBox(resting, INTERNET) : resting, references);
	if (internet && kind === "variables") return variables;
	const called = holding(routed(resting, traffic), traffic);
	return { ...(kind === "variables" ? variables : called), ...join(variables, called) };
}
