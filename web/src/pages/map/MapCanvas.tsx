import { useId, useState } from "react";

import { RegionChip } from "@/components/design/PlacementChips";
import { Popover, PopoverContent, PopoverTrigger, createPopoverHandle } from "@/components/design/Popover";
import { StatusGlyph } from "@/components/design/StatusGlyph";
import { cn } from "@/lib/utils";

import type { Graph, MapEdge, MapNode } from "./graph";
import { CARD_SPACING, PILL_SPACING, roundedPath, routeLine, type Layout } from "./layout";
import { LineDetails } from "./LineDetails";
import { NodeDetails } from "./NodeDetails";
import { TypeIcon, typeLabel } from "./node-kind";
import type { MapScope } from "./useServiceMap";

/** Region chips a card shows before it counts the rest. */
const CARD_REGIONS = 2;
const POPOVER = "w-[300px] max-h-(--available-height) overflow-y-auto p-3";

const edgeKey = (edge: MapEdge) => `${edge.from}:${edge.to}`;

function CardBody({ node }: { node: MapNode }) {
	const { status } = node;
	const more = node.regions.length - CARD_REGIONS;
	return (
		<span className="flex size-full flex-col justify-between p-3">
			<span className="flex min-w-0 items-center gap-2">
				<span className="flex size-7 shrink-0 items-center justify-center rounded-[7px] bg-panel2 text-fg2 [&_svg]:size-4">
					<TypeIcon type={node.resource.type} />
				</span>
				<span className="flex min-w-0 flex-col">
					<span title={node.resource.name} className="truncate text-[13px] font-medium">
						{node.resource.name}
					</span>
					<span className="text-[11.5px] text-fg3">{typeLabel(node.resource.type)}</span>
				</span>
			</span>
			<span className="flex items-center gap-1.5 text-[12px] text-fg2">
				{status === undefined ? (
					<span className="text-fg4">—</span>
				) : (
					<>
						<StatusGlyph glyph={status.glyph} className="size-3" />
						{status.label}
					</>
				)}
			</span>
			<span className="flex gap-1 overflow-hidden whitespace-nowrap">
				{node.regions.slice(0, CARD_REGIONS).map((region) => (
					<RegionChip key={region}>{region}</RegionChip>
				))}
				{more > 0 && <RegionChip>+{more}</RegionChip>}
			</span>
		</span>
	);
}

function PillBody({ node }: { node: MapNode }) {
	const { status } = node;
	return (
		<span title={node.resource.name} className="flex size-full min-w-0 items-center gap-1.5 px-1.5 text-[12px]">
			<span className="shrink-0 text-fg2 [&_svg]:size-3.5">
				<TypeIcon type={node.resource.type} />
			</span>
			<span className="truncate">{node.resource.name}</span>
			{status?.unwell && (
				<span className="ml-auto flex shrink-0 items-center" title={status.label}>
					<StatusGlyph glyph={status.glyph} className="size-3" />
					<span className="sr-only">{status.label}</span>
				</span>
			)}
		</span>
	);
}

/** The graph at `zoom`, each box and line opening its details. */
export function MapCanvas({
	graph,
	layout,
	scope,
	linesHidden,
	zoom,
	compact = false,
	matches,
}: {
	graph: Graph;
	layout: Layout;
	scope: MapScope;
	linesHidden: boolean;
	zoom: number;
	compact?: boolean;
	matches?: (node: MapNode) => boolean;
}) {
	const [popover] = useState(() => createPopoverHandle());
	const canvasId = useId();
	const triggerId = (key: string) => `${canvasId}${key}`;
	const [hovered, setHovered] = useState<string | null>(null);
	const spacing = compact ? PILL_SPACING : CARD_SPACING;
	const { positions, width, height } = layout;
	const byId = new Map(graph.nodes.map((node) => [node.id, node]));
	const matched = new Set(graph.nodes.filter((node) => matches?.(node) ?? true).map((node) => node.id));
	const near = new Set(graph.edges.flatMap(({ from, to }) => (from === hovered || to === hovered ? [from, to] : [])));
	const faded = (id: string) => {
		const unrelated = hovered !== null && hovered !== id && !near.has(id);
		return unrelated || !matched.has(id);
	};
	const select = (id: string) => {
		popover.open(triggerId(id));
	};
	const details = (key: unknown) => {
		const node = graph.nodes.find((n) => n.id === key);
		if (node !== undefined)
			return (
				<PopoverContent side="right" align="start" className={POPOVER}>
					<NodeDetails
						key={node.id}
						node={node}
						graph={graph}
						scope={scope}
						linesHidden={linesHidden}
						onSelect={select}
					/>
				</PopoverContent>
			);
		const edge = graph.edges.find((e) => edgeKey(e) === key);
		if (edge === undefined) return null;
		return (
			<PopoverContent
				side="bottom"
				className={POPOVER}
				onKeyDown={(event) => {
					// The popover's focus guards sit beside its trigger, and inside the SVG they cannot take focus.
					// Tab carries on from the line itself.
					if (event.key !== "Tab") return;
					popover.close();
					document.getElementById(triggerId(edgeKey(edge)))?.focus();
				}}
			>
				<LineDetails caller={byId.get(edge.from)!} target={byId.get(edge.to)!} edge={edge} />
			</PopoverContent>
		);
	};
	return (
		<div className="relative mx-auto" style={{ width: width * zoom, height: height * zoom }}>
			<div
				className="absolute top-0 left-0 origin-top-left"
				style={{ width, height, transform: `scale(${String(zoom)})` }}
			>
				<svg width={width} height={height} className="absolute inset-0 overflow-visible">
					<defs>
						{["fg4", "err"].map((tone) => (
							<marker
								key={tone}
								id={`map-head-${tone}`}
								viewBox="0 0 8 8"
								refX="7"
								refY="4"
								markerWidth="7"
								markerHeight="7"
								orient="auto"
							>
								<path d="M0,0 L8,4 L0,8 z" fill={`var(--${tone})`} />
							</marker>
						))}
					</defs>
					{/* Flagged lines paint last, on top of the lines they share a run with. */}
					{graph.edges
						.toSorted((a, b) => a.unresolved.length - b.unresolved.length)
						.map((edge) => {
							const caller = byId.get(edge.from)!;
							const target = byId.get(edge.to)!;
							const path = roundedPath(routeLine(positions.get(edge.from)!, positions.get(edge.to)!, spacing));
							const broken = edge.unresolved.length > 0;
							const tone = broken ? "err" : "fg4";
							const unrelated = hovered !== null && hovered !== edge.from && hovered !== edge.to;
							const hidden = !matched.has(edge.from) && !matched.has(edge.to);
							const reading = `${caller.resource.name} reads variables from ${target.resource.name}`;
							const key = edgeKey(edge);
							return (
								<g key={key} className={cn("group", (unrelated || hidden) && "opacity-15")}>
									<path
										data-line={broken ? "unresolved" : "reference"}
										d={path}
										fill="none"
										stroke={`var(--${tone})`}
										strokeWidth={1.4}
										strokeDasharray={broken ? "5 4" : undefined}
										markerEnd={`url(#map-head-${tone})`}
									/>
									<PopoverTrigger
										handle={popover}
										id={triggerId(key)}
										payload={key}
										nativeButton={false}
										render={<path d={path} fill="none" stroke="transparent" strokeWidth={12} />}
										aria-label={broken ? `${reading}, can’t resolve in ${edge.unresolved.join(" and ")}` : reading}
										className="outline-none [pointer-events:stroke] focus-visible:stroke-ring/40"
									/>
								</g>
							);
						})}
				</svg>
				{graph.nodes.map((node) => {
					const at = positions.get(node.id)!;
					return (
						<PopoverTrigger
							key={node.id}
							handle={popover}
							id={triggerId(node.id)}
							payload={node.id}
							aria-label={`${node.resource.name}, ${typeLabel(node.resource.type)}`}
							onPointerEnter={() => {
								setHovered(node.id);
							}}
							onPointerLeave={() => {
								setHovered(null);
							}}
							className={cn(
								"absolute block overflow-hidden bg-raise text-left shadow-[0_0_0_1px_var(--line)] outline-none focus-visible:ring-2 focus-visible:ring-ring aria-expanded:shadow-[0_0_0_2px_var(--fg)]",
								compact ? "rounded-control" : "rounded-card",
								faded(node.id) && "opacity-30",
							)}
							style={{ left: at.x, top: at.y, width: spacing.width, height: spacing.height }}
						>
							{compact ? <PillBody node={node} /> : <CardBody node={node} />}
						</PopoverTrigger>
					);
				})}
				<Popover handle={popover}>{({ payload }) => details(payload)}</Popover>
			</div>
		</div>
	);
}
