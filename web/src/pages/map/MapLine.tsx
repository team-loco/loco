import { memo } from "react";

import { PopoverTrigger } from "@/components/design/Popover";
import { cn } from "@/lib/utils";

import type { DetailsHandle } from "./details-handle";
import { isBad, type MapEdge } from "./graph";
import { pointing, type OnPoint } from "./pointing";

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
export function FailingMark({ at }: { at: string }) {
	return (
		<g data-mark="failing" transform={`translate(${at})`} aria-hidden>
			<circle r={7} fill="var(--panel)" stroke="var(--err)" strokeWidth={1.4} />
			<path d="M0 -3.5 V0.8 M0 3 V3.6" stroke="var(--err)" strokeWidth={1.8} strokeLinecap="round" />
		</g>
	);
}

/** A line between two boxes, which opens its details. It draws again only when one of its props changes. */
export const MapLine = memo(function MapLine({
	id,
	lineKey,
	edge,
	path,
	mark,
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
	path: string;
	/** Where a failing line is marked. */
	mark: string;
	/** The names of the boxes it joins. */
	from: string;
	to: string;
	details: DetailsHandle;
	lit: boolean;
	faded: boolean;
	onPoint: OnPoint;
}) {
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
				markerStart={`url(#map-tail-${tone})`}
				markerEnd={`url(#map-head-${tone})`}
			/>
			{lit && edge.kind === "traffic" && (
				<path d={path} fill="none" stroke="var(--panel)" strokeWidth={2} strokeDasharray="3 13" className="map-flow" />
			)}
			{kind === "failing" && <FailingMark at={mark} />}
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
