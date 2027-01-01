import type { MapSize, Point } from "./geometry";

/** A line through the middles of the held box and each box it is level with or right above or below. */
export function Guides({
	positions,
	held,
	size,
}: {
	positions: ReadonlyMap<string, Point>;
	held: string;
	size: MapSize;
}) {
	const at = positions.get(held);
	if (at === undefined) return null;
	const middle = ({ x, y }: Point) => ({ x: x + size.width / 2, y: y + size.height / 2 });
	const from = middle(at);
	const linedUp = ({ x, y }: Point) => Math.abs(x - at.x) < 1 || Math.abs(y - at.y) < 1;
	return [...positions]
		.filter(([id, other]) => id !== held && linedUp(other))
		.map(([id, other]) => {
			const to = middle(other);
			return (
				<path
					key={id}
					d={`M${String(from.x)},${String(from.y)} L${String(to.x)},${String(to.y)}`}
					stroke="var(--info)"
					strokeWidth={1}
					aria-hidden
				/>
			);
		});
}
