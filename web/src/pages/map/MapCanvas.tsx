import type { ServiceMapIcon } from "@gen/loco/environment/v1/environment_pb";
import { GlobeIcon } from "lucide-react";
import { Fragment, lazy, Suspense, useId, useState, type Ref } from "react";

import { Popover, PopoverContent } from "@/components/design/Popover";
import { Skeleton } from "@/components/design/Skeleton";
import { resourcePath, type LineKind } from "@/lib/routes";
import { cn } from "@/lib/utils";

import { INTERNET } from "./boxes";
import type { DetailsHandle } from "./details-handle";
import { verdict, type HeldVolume, type Writes } from "./dock";
import { lineKey, pathOf, type MapLayout } from "./geometry";
import { isBad, type Graph, type MapEdge, type MapNode } from "./graph";
import { LineDetails } from "./LineDetails";
import { Guides } from "./Guides";
import { HELD_BOX, MapBox } from "./MapBox";
import { MapLine } from "./MapLine";
import { pointing } from "./pointing";
import { Socket, VolumeFoot } from "./VolumeFoot";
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

/** The end a line has that is no resource. */
function InternetBody({ compact }: { compact: boolean }) {
	return (
		<span className={cn("flex size-full items-center gap-2 text-fg2", compact ? "px-2 text-[12.5px]" : "px-3")}>
			<GlobeIcon className={compact ? "size-3.5" : "size-4"} aria-hidden />
			<span className="truncate text-[13px] font-medium">Internet</span>
		</span>
	);
}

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
	dock,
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
	/** The volume held, and how one is picked up and put down; `onPickUp` is unset for those who can't write. */
	dock?:
		| {
				writes: Writes;
				held: HeldVolume | undefined;
				onPickUp: ((volumeId: string) => void) | undefined;
				onPut: (boxId: string) => void;
		  }
		| undefined;
	ref?: Ref<HTMLDivElement> | undefined;
}) {
	const canvasId = useId();
	const triggerId = (key: string) => `${canvasId}${key}`;
	// The box or line pointed at or focused from the keyboard.
	const [active, setActive] = useState<string | null>(null);
	// The pointer rests on a box that was just dropped, which is no reason to fade the others.
	if (held !== undefined && active !== null) setActive(null);
	const { positions, size, x, y, width, height } = layout;
	const byId = new Map(graph.nodes.map((node) => [node.id, node]));
	const matched = new Set(graph.nodes.filter((node) => matches?.(node) ?? true).map((node) => node.id));
	const nameOf = (id: string) => (id === INTERNET ? "Internet" : byId.get(id)!.resource.name);
	const internet = positions.get(INTERNET);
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
		<div ref={ref} className="relative" style={{ width: width * zoom, height: height * zoom }}>
			<div
				className="absolute top-0 left-0 origin-top-left overflow-clip"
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
						{["fg4", "fg2", "err"].map((tone) => (
							<marker
								key={tone}
								id={`map-tail-${tone}`}
								viewBox="-4 -4 8 8"
								markerWidth="8"
								markerHeight="8"
								markerUnits="userSpaceOnUse"
							>
								<circle r={3} fill={`var(--${tone})`} />
							</marker>
						))}
					</defs>
					{/* Flagged lines paint last, on top of the lines they share a run with. */}
					{graph.edges
						.toSorted((a, b) => Number(isBad(a)) - Number(isBad(b)))
						.map((edge) => {
							const key = edgeKey(edge);
							const line = layout.lines.get(key);
							if (line === undefined) return null;
							const lit = isLit(edge);
							const unrelated = pointed !== null && !lit;
							const hidden = !matched.has(edge.from) && !matched.has(edge.to);
							return (
								<MapLine
									key={key}
									id={triggerId(key)}
									lineKey={key}
									edge={edge}
									path={pathOf(line)}
									from={nameOf(edge.from)}
									to={nameOf(edge.to)}
									details={popover}
									lit={lit}
									faded={unrelated || hidden}
									onPoint={setActive}
								/>
							);
						})}
					{held !== undefined && <Guides positions={positions} held={held} size={size} />}
				</svg>
				{/* The map's origin, which the boxes are placed from: a drag that grows the area around them moves only this. */}
				<div className="absolute" style={{ transform: `translate(${String(-x)}px, ${String(-y)}px)` }}>
					{graph.nodes.map((node) => {
						const at = positions.get(node.id);
						if (at === undefined) return null;
						const says = dock?.held && verdict(node, dock.held, scope.environmentId, dock.writes);
						const { volume } = node;
						return (
							<Fragment key={node.id}>
								<MapBox
									id={triggerId(node.id)}
									node={node}
									at={at}
									size={size}
									details={popover}
									compact={compact}
									faded={faded(node.id)}
									held={node.id === held}
									onPoint={setActive}
								/>
								{dock && volume && !compact && (
									<VolumeFoot
										boxId={node.id}
										volumeId={volume.volumeId}
										name={volume.volumeName}
										at={at}
										size={size}
										faded={faded(node.id)}
										held={dock.held?.volume.id === volume.volumeId}
										href={resourcePath(scope.orgId, scope.workspaceId, volume.volumeId, { env: scope.envSlug })}
										lifted={node.id === held}
										onPickUp={dock.writes(node.id) ? dock.onPickUp : undefined}
									/>
								)}
								{says && <Socket boxId={node.id} at={at} size={size} {...says} onDrop={dock.onPut} />}
							</Fragment>
						);
					})}
					{internet !== undefined && (
						<div
							role="group"
							aria-label="Internet"
							data-box={INTERNET}
							{...pointing(INTERNET, setActive)}
							className={cn(
								"absolute block overflow-hidden rounded-control bg-panel outline-1 outline-fg4 -outline-offset-1 outline-dashed transition-[scale,box-shadow,opacity] duration-150 motion-reduce:transition-none",
								pointed !== null && !near.has(INTERNET) && "opacity-30",
								held === INTERNET && HELD_BOX,
							)}
							style={{ left: internet.x, top: internet.y, width: size.width, height: size.height }}
						>
							<InternetBody compact={compact} />
						</div>
					)}
				</div>
				<Popover handle={popover}>{({ payload }) => content(payload)}</Popover>
			</div>
		</div>
	);
}
