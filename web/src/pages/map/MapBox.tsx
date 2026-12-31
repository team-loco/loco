import { memo, type CSSProperties } from "react";

import { RegionChip } from "@/components/design/PlacementChips";
import { PopoverTrigger } from "@/components/design/Popover";
import { StatusGlyph } from "@/components/design/StatusGlyph";
import { cn } from "@/lib/utils";

import type { DetailsHandle } from "./details-handle";
import type { MapSize, Point } from "./geometry";
import type { MapNode } from "./graph";
import { NodeIcon, nodeLabel, type NodeStatus } from "./node-kind";
import { pointing, type OnPoint } from "./pointing";

/** The box's status as a glyph, named for those who can't see it. */
function Status({ status, id }: { status: NodeStatus; id: string }) {
	const where = status.troubled.length === 0 ? "" : ` in ${status.troubled.join(" and ")}`;
	const name = `${status.label}${where}`;
	return (
		<span id={id} className="ml-auto flex shrink-0 items-center" title={name}>
			<StatusGlyph glyph={status.glyph} className="size-3.5" />
			<span className="sr-only">{name}</span>
		</span>
	);
}

function CardBody({ node, statusId }: { node: MapNode; statusId: string }) {
	const { status } = node;
	const [troubled, ...more] = status?.troubled ?? [];
	return (
		<span className="flex size-full items-center gap-2.5 px-3">
			<span className="shrink-0 text-fg2 [&_svg]:size-5">
				<NodeIcon node={node} />
			</span>
			<span className="flex min-w-0 flex-col">
				<span title={node.resource.name} className="truncate text-[13.5px] font-semibold">
					{node.resource.name}
				</span>
				{/* A problem in some regions takes the type's line, which the icon also tells. */}
				{troubled === undefined ? (
					<span className="text-[12px] text-fg3">{nodeLabel(node)}</span>
				) : (
					<span className="flex min-w-0 whitespace-nowrap [&>span]:min-w-0">
						<RegionChip title={status?.troubled.join(", ") ?? ""}>
							<span className="truncate">{more.length === 0 ? troubled : `${String(more.length + 1)} regions`}</span>
						</RegionChip>
					</span>
				)}
			</span>
			{status !== undefined && <Status status={status} id={statusId} />}
		</span>
	);
}

function PillBody({ node, statusId }: { node: MapNode; statusId: string }) {
	const { status } = node;
	return (
		<span title={node.resource.name} className="flex size-full min-w-0 items-center gap-1.5 px-2 text-[12.5px]">
			<span className="shrink-0 text-fg2 [&_svg]:size-3.5">
				<NodeIcon node={node} />
			</span>
			<span className="truncate font-medium">{node.resource.name}</span>
			{status?.unwell && <Status status={status} id={statusId} />}
		</span>
	);
}

/** The ID of the box an element is part of. */
export const boxAt = (element: Element) => element.closest("[data-box]")?.getAttribute("data-box") ?? undefined;

/** Tells the boxes inside an element which point of the map is its top left corner. */
export const originStyle = ({ x, y }: Point) =>
	({ "--map-x": `${String(x)}px`, "--map-y": `${String(y)}px` }) as CSSProperties;

/** Puts a box at its place on the map. */
export const boxStyle = ({ x, y }: Point, { width, height }: MapSize): CSSProperties => ({
	left: `calc(${String(x)}px - var(--map-x))`,
	top: `calc(${String(y)}px - var(--map-y))`,
	width,
	height,
});

/** A resource's box, which opens its details. It draws again only when one of its props changes. */
export const MapBox = memo(function MapBox({
	id,
	node,
	at,
	size,
	details,
	compact,
	faded,
	held,
	onPoint,
}: {
	id: string;
	node: MapNode;
	at: Point;
	size: MapSize;
	details: DetailsHandle;
	compact: boolean;
	faded: boolean;
	held: boolean;
	onPoint: OnPoint;
}) {
	const statusId = `${id}-status`;
	// The same test CardBody and PillBody draw the status by.
	const described = compact ? node.status?.unwell === true : node.status !== undefined;
	return (
		<PopoverTrigger
			handle={details}
			id={id}
			payload={node.id}
			data-box={node.id}
			aria-label={`${node.resource.name}, ${nodeLabel(node)}`}
			aria-describedby={described ? statusId : undefined}
			{...pointing(node.id, onPoint)}
			className={cn(
				"absolute block overflow-hidden bg-raise text-left shadow-[0_0_0_1px_var(--line)] outline-none focus-visible:ring-2 focus-visible:ring-ring aria-expanded:shadow-[0_0_0_2px_var(--fg)]",
				compact ? "rounded-control" : "rounded-card",
				faded && "opacity-30",
				held && "z-10 shadow-pop",
			)}
			style={boxStyle(at, size)}
		>
			{compact ? <PillBody node={node} statusId={statusId} /> : <CardBody node={node} statusId={statusId} />}
		</PopoverTrigger>
	);
});
