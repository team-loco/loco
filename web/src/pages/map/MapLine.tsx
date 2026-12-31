import { memo } from "react";

import { PopoverTrigger } from "@/components/design/Popover";
import { cn } from "@/lib/utils";

import type { DetailsHandle } from "./details-handle";
import { pathOf, type Curve } from "./geometry";
import { isBad, type MapEdge } from "./graph";
import { pointing, type OnPoint } from "./pointing";
import { pointOn } from "./route";

/** How a line is read out, and its kind for the page's styles and tests. */
function lineText(edge: MapEdge, from: string, to: string) {
	if (edge.kind === "traffic") {
		const reading = `${from} calls ${to}`;
		return edge.failing ? { kind: "failing", reading: `${reading}, most calls failing` } : { kind: "traffic", reading };
	}
	const reading = `${from} reads variables from ${to}`;
	return edge.unresolved.length > 0
		? { kind: "unresolved", reading: `${reading}, can’t resolve in ${edge.unresolved.join(" and ")}` }
		: { kind: "reference", reading };
}

/** The mark that tells a failing line apart without its colour. */
export function FailingMark({ x, y }: { x: number; y: number }) {
	return (
		<g data-mark="failing" transform={`translate(${String(x)} ${String(y)})`} aria-hidden>
			<circle r={7} fill="var(--panel)" stroke="var(--err)" strokeWidth={1.4} />
			<path d="M0 -3.5 V0.8 M0 3 V3.6" stroke="var(--err)" strokeWidth={1.8} strokeLinecap="round" />
		</g>
	);
}

/** A point halfway along a line's curves. */
function middleOf(curves: readonly Curve[]) {
	const half = curves.length / 2;
	const curve = curves[Math.floor(half)]!;
	return Number.isInteger(half) ? curve[0] : pointOn(curve, 0.5);
}

/** A line between two boxes, which opens its details. It draws again only when one of its props changes. */
export const MapLine = memo(function MapLine({
	id,
	lineKey,
	edge,
	curves,
	from,
	to,
	details,
	lit,
	faded,
	onPoint,
}: {
	id: string;
	lineKey: string;
	edge: MapEdge;
	curves: readonly Curve[];
	/** The names of the boxes it joins. */
	from: string;
	to: string;
	details: DetailsHandle;
	lit: boolean;
	faded: boolean;
	onPoint: OnPoint;
}) {
	const path = pathOf(curves);
	const resting = lit ? "fg2" : "fg4";
	const tone = isBad(edge) ? "err" : resting;
	const { kind, reading } = lineText(edge, from, to);
	return (
		<g className={cn(faded && "opacity-15")}>
			<path
				data-line={kind}
				d={path}
				fill="none"
				stroke={`var(--${tone})`}
				strokeWidth={lit ? 2 : 1.4}
				strokeDasharray={kind === "unresolved" ? "5 4" : undefined}
				markerEnd={`url(#map-head-${tone})`}
			/>
			{kind === "failing" && <FailingMark {...middleOf(curves)} />}
			<PopoverTrigger
				handle={details}
				id={id}
				payload={lineKey}
				nativeButton={false}
				render={<path d={path} fill="none" stroke="transparent" strokeWidth={12} />}
				aria-label={reading}
				className="outline-none [pointer-events:stroke] focus-visible:stroke-ring/40"
				{...pointing(lineKey, onPoint)}
			/>
		</g>
	);
});
