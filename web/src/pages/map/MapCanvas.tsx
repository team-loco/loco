import type { ServiceMapIcon } from "@gen/loco/environment/v1/environment_pb";
import { GlobeIcon } from "lucide-react";
import { lazy, Suspense, useId, useState, type ComponentProps, type FocusEvent, type Ref } from "react";

import { RegionChip } from "@/components/design/PlacementChips";
import { Popover, PopoverContent, PopoverTrigger, createPopoverHandle } from "@/components/design/Popover";
import { StatusGlyph } from "@/components/design/StatusGlyph";
import { Skeleton } from "@/components/design/Skeleton";
import type { LineKind } from "@/lib/routes";
import { cn } from "@/lib/utils";

import { lineKey, pathOf, type Curve, type MapLayout } from "./geometry";
import { INTERNET, isBad, type Graph, type MapEdge, type MapNode } from "./graph";
import { LineDetails } from "./LineDetails";
import { NodeIcon, nodeLabel, type NodeStatus } from "./node-kind";
import { pointOn } from "./route";
import type { MapScope } from "./useServiceMap";

/** A box's details bring the Resources page's row menu, so they load when first opened. */
const NodeDetails = lazy(async () => {
	try {
		return { default: (await import("./NodeDetails")).NodeDetails };
	} catch {
		return { default: () => <p className="m-0 text-[13px]">Couldn’t load the details. Reload the page.</p> };
	}
});

const POPOVER = "w-[300px] max-h-(--available-height) overflow-y-auto p-3";

const edgeKey = (edge: MapEdge) => lineKey(edge.from, edge.to);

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
			<span className="flex size-8 shrink-0 items-center justify-center rounded-[7px] bg-panel2 text-fg2 [&_svg]:size-4">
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

/** The end a line has that is no resource. */
function InternetBody({ compact }: { compact: boolean }) {
	return (
		<span className={cn("flex size-full items-center gap-2 text-fg2", compact ? "px-2 text-[12.5px]" : "px-3")}>
			<GlobeIcon className={compact ? "size-3.5" : "size-4"} aria-hidden />
			<span className="truncate text-[13px] font-medium">Internet</span>
		</span>
	);
}

/** How a line is read out, and its kind for the page's styles and tests. */
function lineText(edge: MapEdge, nameOf: (id: string) => string) {
	const [from, to] = [nameOf(edge.from), nameOf(edge.to)];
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

/** Opens the details of a map's box or line. */
export type DetailsHandle = NonNullable<ComponentProps<typeof PopoverTrigger>["handle"]>;
export const createDetailsHandle = (): DetailsHandle => createPopoverHandle();

/** The ID of the box an element is part of. */
export const boxAt = (element: Element) => element.closest("[data-box]")?.getAttribute("data-box") ?? undefined;

/** The graph at `zoom`, each box and line opening its details. */
export function MapCanvas({
	graph,
	layout,
	scope,
	known,
	zoom,
	details: popover,
	compact = false,
	matches,
	held,
	onPickIcon,
	ref,
}: {
	graph: Graph;
	layout: MapLayout;
	scope: MapScope;
	/** The kind of line the graph has, once its lines are read. */
	known: LineKind | undefined;
	zoom: number;
	details: DetailsHandle;
	compact?: boolean;
	matches?: (node: MapNode) => boolean;
	/** The box being dragged. */
	held?: string | undefined;
	/** Lets the reader pick a service's icon. */
	onPickIcon?: ((id: string, icon: ServiceMapIcon) => void) | undefined;
	ref?: Ref<HTMLDivElement> | undefined;
}) {
	const canvasId = useId();
	const triggerId = (key: string) => `${canvasId}${key}`;
	// The box or line pointed at or focused from the keyboard.
	const [active, setActive] = useState<string | null>(null);
	const { positions, size, x, y, width, height } = layout;
	const byId = new Map(graph.nodes.map((node) => [node.id, node]));
	const matched = new Set(graph.nodes.filter((node) => matches?.(node) ?? true).map((node) => node.id));
	const nameOf = (id: string) => (id === INTERNET ? "Internet" : byId.get(id)!.resource.name);
	const internet = graph.edges.some((edge) => edge.from === INTERNET) ? positions.get(INTERNET) : undefined;
	// A poll can remove what is pointed at without its leave event.
	const ids = [...graph.nodes.map(({ id }) => id), ...graph.edges.map(edgeKey), ...(internet ? [INTERNET] : [])];
	const drawn = active !== null && ids.includes(active);
	const pointed = drawn ? active : null;
	const isLit = (edge: MapEdge) => edge.from === pointed || edge.to === pointed || edgeKey(edge) === pointed;
	const near = new Set([pointed, ...graph.edges.filter(isLit).flatMap(({ from, to }) => [from, to])]);
	const faded = (id: string) => {
		const unrelated = pointed !== null && !near.has(id);
		return unrelated || !matched.has(id);
	};
	const pointing = (key: string) => ({
		onPointerEnter: () => {
			setActive(key);
		},
		onPointerLeave: () => {
			setActive(null);
		},
		onFocus: (event: FocusEvent) => {
			if (event.currentTarget.matches(":focus-visible")) setActive(key);
		},
		onBlur: () => {
			setActive(null);
		},
	});
	const select = (id: string) => {
		popover.open(triggerId(id));
	};
	const content = (key: unknown) => {
		const node = graph.nodes.find((n) => n.id === key);
		if (node !== undefined)
			return (
				<PopoverContent side="right" align="start" className={POPOVER}>
					<Suspense fallback={<Skeleton className="h-40 w-full" />}>
						<NodeDetails
							key={node.id}
							node={node}
							graph={graph}
							scope={scope}
							connections={known}
							onSelect={select}
							onPickIcon={onPickIcon}
						/>
					</Suspense>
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
				<LineDetails caller={nameOf(edge.from)} target={nameOf(edge.to)} edge={edge} />
			</PopoverContent>
		);
	};
	return (
		<div ref={ref} className="relative m-auto shrink-0" style={{ width: width * zoom, height: height * zoom }}>
			<div
				className="absolute top-0 left-0 origin-top-left"
				style={{ width, height, transform: `scale(${String(zoom)})` }}
			>
				<svg
					width={width}
					height={height}
					viewBox={[x, y, width, height].join(" ")}
					className="absolute inset-0 overflow-visible"
				>
					<defs>
						{["fg4", "fg2", "err"].map((tone) => (
							<marker
								key={tone}
								id={`map-head-${tone}`}
								viewBox="0 0 8 8"
								refX="7"
								refY="4"
								markerWidth="8"
								markerHeight="8"
								markerUnits="userSpaceOnUse"
								orient="auto"
							>
								<path d="M0,0 L8,4 L0,8 z" fill={`var(--${tone})`} />
							</marker>
						))}
					</defs>
					{/* Flagged lines paint last, on top of the lines they share a run with. */}
					{graph.edges
						.toSorted((a, b) => Number(isBad(a)) - Number(isBad(b)))
						.map((edge) => {
							const key = edgeKey(edge);
							const curves = layout.lines.get(key);
							if (curves === undefined) return null;
							const path = pathOf(curves);
							const bad = isBad(edge);
							const lit = isLit(edge);
							const resting = lit ? "fg2" : "fg4";
							const tone = bad ? "err" : resting;
							const unrelated = pointed !== null && !lit;
							const hidden = !matched.has(edge.from) && !matched.has(edge.to);
							const { kind, reading } = lineText(edge, nameOf);
							return (
								<g key={key} className={cn((unrelated || hidden) && "opacity-15")}>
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
										handle={popover}
										id={triggerId(key)}
										payload={key}
										nativeButton={false}
										render={<path d={path} fill="none" stroke="transparent" strokeWidth={12} />}
										aria-label={reading}
										className="outline-none [pointer-events:stroke] focus-visible:stroke-ring/40"
										{...pointing(key)}
									/>
								</g>
							);
						})}
				</svg>
				{graph.nodes.map((node) => {
					const at = positions.get(node.id);
					if (at === undefined) return null;
					const statusId = `${triggerId(node.id)}-status`;
					// The same test CardBody and PillBody draw the status by.
					const described = compact ? node.status?.unwell === true : node.status !== undefined;
					return (
						<PopoverTrigger
							key={node.id}
							handle={popover}
							id={triggerId(node.id)}
							payload={node.id}
							data-box={node.id}
							aria-label={`${node.resource.name}, ${nodeLabel(node)}`}
							aria-describedby={described ? statusId : undefined}
							{...pointing(node.id)}
							className={cn(
								"absolute block overflow-hidden bg-raise text-left shadow-[0_0_0_1px_var(--line)] outline-none focus-visible:ring-2 focus-visible:ring-ring aria-expanded:shadow-[0_0_0_2px_var(--fg)]",
								compact ? "rounded-control" : "rounded-card",
								faded(node.id) && "opacity-30",
								node.id === held && "z-10 shadow-pop",
							)}
							style={{ left: at.x - x, top: at.y - y, width: size.width, height: size.height }}
						>
							{compact ? <PillBody node={node} statusId={statusId} /> : <CardBody node={node} statusId={statusId} />}
						</PopoverTrigger>
					);
				})}
				{internet !== undefined && (
					<div
						role="group"
						aria-label="Internet"
						onPointerEnter={pointing(INTERNET).onPointerEnter}
						onPointerLeave={pointing(INTERNET).onPointerLeave}
						className={cn(
							"absolute block overflow-hidden bg-panel outline-1 outline-fg4 -outline-offset-1 outline-dashed",
							compact ? "rounded-control" : "rounded-card",
							pointed !== null && !near.has(INTERNET) && "opacity-30",
						)}
						style={{ left: internet.x - x, top: internet.y - y, width: size.width, height: size.height }}
					>
						<InternetBody compact={compact} />
					</div>
				)}
				<Popover handle={popover}>{({ payload }) => content(payload)}</Popover>
			</div>
		</div>
	);
}
