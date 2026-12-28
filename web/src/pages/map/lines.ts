import { hold, relink, withBox } from "./arrange";
import { join, type Area, type MapLayout, type Point } from "./geometry";
import { INTERNET } from "./graph";
import type { Link } from "./route";

/** Where the Internet's box stands: left of every box, level with the public ones. */
function internetPlace({ positions, size }: MapLayout, publicIds: readonly string[]): Point | undefined {
	const level = publicIds.flatMap((id) => positions.get(id)?.y ?? []);
	if (level.length === 0) return undefined;
	const left = Math.min(...[...positions.values()].map(({ x }) => x));
	return { x: left - size.width - size.ranksep, y: level.reduce((sum, y) => sum + y, 0) / level.length };
}

/**
 * The map drawn with each kind of line. Both have every box at the same place, and the area holds both, so
 * changing the kind moves nothing. The Internet has its place while a resource is public, lines or no lines.
 * `held` is the map with a box being dragged.
 */
export function lineLayouts({
	resting,
	held,
	publicIds,
	traffic,
}: {
	resting: MapLayout;
	held: { id: string; layout: MapLayout } | null;
	publicIds: readonly string[];
	traffic: readonly Link[];
}): { variables: MapLayout; traffic: MapLayout; area: Area } {
	const at = internetPlace(resting, publicIds);
	const withInternet = (layout: MapLayout) => (at === undefined ? layout : withBox(layout, INTERNET, at));
	const variables = withInternet(held?.layout ?? resting);
	const rested = relink(withInternet(resting), traffic);
	const to = held?.layout.positions.get(held.id);
	const called = held === null || to === undefined ? rested : hold(rested, held.id, to, traffic);
	return { variables, traffic: called, area: join(variables, called) };
}
