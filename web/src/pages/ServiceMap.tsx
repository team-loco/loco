import { Scope } from "@gen/loco/token/v1/token_pb";
import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { MaximizeIcon, MinusIcon, PlusIcon } from "lucide-react";
import { useQueryState } from "nuqs";
import { useRef, useState, type ReactNode } from "react";

import { Button } from "@/components/design/Button";
import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { NoEnvironments } from "@/components/NoEnvironments";
import { EmptyState } from "@/components/design/EmptyState";
import { ErrorState, PartialError } from "@/components/design/ErrorState";
import { FactChips } from "@/components/design/FactChips";
import { InlineCode } from "@/components/design/InlineCode";
import { Notice } from "@/components/design/Notice";
import { Page, PageHeader, PageLoading, Section } from "@/components/design/Page";
import { SaveBar } from "@/components/design/SaveBar";
import { SearchInput } from "@/components/design/SearchInput";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useMyScopes } from "@/hooks/useMyScopes";
import { useOnScreen } from "@/hooks/useOnScreen";
import { useWidth } from "@/hooks/useWidth";
import { lineKindParser, type LineKind } from "@/lib/routes";
import { cn } from "@/lib/utils";
import { align, arrange, drop } from "@/pages/map/arrange";
import {
	changesFrom,
	NO_BOXES,
	positionsOf,
	toSend,
	withChanges,
	withSent,
	withoutPositions,
	type Box,
	type Boxes,
} from "@/pages/map/boxes";
import { dragBox } from "@/pages/map/drag-box";
import {
	isBad,
	matchesFilter,
	publicIds,
	withIcons,
	type Graph,
	type MapNode,
	type VariableEdge,
} from "@/pages/map/graph";
import { CARD_SIZE, fitZoom, join, type Area, type MapLayout, type Point } from "@/pages/map/geometry";
import { drawnMap } from "@/pages/map/lines";
import { LineToggle } from "@/pages/map/LineToggle";
import { createDetailsHandle } from "@/pages/map/details-handle";
import { boxAt } from "@/pages/map/MapBox";
import { MapCanvas } from "@/pages/map/MapCanvas";
import { FailingMark } from "@/pages/map/MapLine";
import { nodeLabel } from "@/pages/map/node-kind";
import { OpenOnProblem } from "@/pages/map/OpenOnProblem";
import { useBoxes, useSaveBoxes } from "@/pages/map/useBoxes";
import { useDragPan, type Grab } from "@/pages/map/useDragPan";
import { useMapGestures } from "@/pages/map/useMapGestures";
import { allowedZoom, zoomAround } from "@/pages/map/zoom";
import { useMapLayout } from "@/pages/map/useMapLayout";
import { FailedReads } from "@/components/design/FailedReads";
import { useServiceMap, type MapScope } from "@/pages/map/useServiceMap";
import { trafficEdges, useTraffic } from "@/pages/map/useTraffic";
import { mapFailures } from "@/pages/map/map-failures";
import { TrafficStatus } from "@/pages/map/TrafficStatus";
import { LeaveGuard } from "@/pages/resource/LeaveGuard";

/** The smallest zoom the map opens at: names are 13.5px at full size and stay at least 11px. */
const OPENING_ZOOM = 11 / 13.5;
const ZOOM_STEP = 0.1;
const ALL_REGIONS = "all";
/** The map's frame follows the height of what it draws, between these. */
const MIN_HEIGHT = 360;
const MAX_HEIGHT = "max(420px, 100svh - 320px)";

/** What a person who can arrange the map does with it. */
interface Arranging {
	change: (id: string, box: Box) => void;
	/** Undefined when every box is at its automatic place. */
	reset: (() => void) | undefined;
}

/** The room drags have made around the map. Its frame keeps the height it had, and nothing on screen moves. */
interface Room {
	area: Area;
	height: number;
}

function MapView({
	graph: references,
	traffic,
	kind,
	setKind,
	known,
	status,
	layout: resting,
	scope,
	arranging,
	opened,
	setOpened,
}: {
	/** The boxes, with the lines variables draw. */
	graph: Graph<VariableEdge>;
	traffic: Graph["edges"];
	kind: LineKind;
	setKind: (kind: LineKind) => void;
	/** Whether the lines of this kind are read. */
	known: boolean;
	/** What the lines stand for, or why there are none. */
	status: ReactNode;
	layout: MapLayout;
	scope: MapScope;
	arranging: Arranging | undefined;
	/** Fit and going back to a saved layout close it. */
	opened: Room | null;
	setOpened: (room: Room | null) => void;
}) {
	const [details] = useState(createDetailsHandle);
	// The box being dragged, and the area its drag has opened up so far.
	const [held, setHeld] = useState<{ id: string; at: Point; area: Area } | null>(null);
	const lines = {
		references: references.edges,
		traffic,
		publicIds: publicIds(references.nodes, scope.environmentId),
		kind,
	};
	const map = drawnMap({ ...lines, resting, held });
	const graph: Graph = kind === "variables" ? references : { nodes: references.nodes, edges: traffic };
	const room = held?.area ?? opened?.area;
	const area = room === undefined ? map : join(room, map);
	const canvasRef = useRef<HTMLDivElement>(null);
	const [query, setQuery] = useState("");
	const [region, setRegion] = useState(ALL_REGIONS);
	// The zoom picked, and the one the frame's height follows: a wheel or a pinch leaves the frame as it is.
	const [picked, setPicked] = useState<{ zoom: number; frame: number } | null>(null);
	const [width, measure] = useWidth();
	const viewportRef = useRef<HTMLDivElement>(null);
	const regions = [...new Set(graph.nodes.flatMap((node) => node.regions))].toSorted();
	// A picked region that no box is in any more gives way to all of them.
	if (region !== ALL_REGIONS && !regions.includes(region)) setRegion(ALL_REGIONS);
	const inRegion = region === ALL_REGIONS ? "" : region;
	const matches = (node: MapNode) => matchesFilter(node, nodeLabel(node), query, inRegion);
	const filtering = query.trim() !== "" || inRegion !== "";
	const opening = width === 0 ? 1 : Math.max(OPENING_ZOOM, fitZoom(map, width));
	const { zoom, frame } = picked ?? { zoom: opening, frame: opening };
	const zoomTo = (to: number) => {
		const next = allowedZoom(zoom, to);
		zoomAround(viewportRef.current!, canvasRef.current!, () => {
			setPicked({ zoom: next, frame: next });
		});
	};
	const grab: Grab = (target, press) => {
		const id = boxAt(target);
		if (arranging === undefined || id === undefined) return undefined;
		const from = resting.positions.get(id);
		const [scroller, canvas] = [viewportRef.current, canvasRef.current];
		if (from === undefined) return undefined;
		if (scroller === null || canvas === null) return undefined;
		details.close();
		setPicked({ zoom, frame });
		const height = opened?.height ?? scroller.offsetHeight;
		setOpened({ area, height });
		const others = [...resting.positions].filter(([other]) => other !== id).map(([, at]) => at);
		return dragBox({
			press,
			from,
			area,
			zoom,
			scroller,
			canvas,
			layoutAt: (at, dropped) => {
				const lined = align(at, others);
				return dropped
					? drawnMap({ ...lines, resting: drop(resting, id, lined, references.edges), held: null })
					: drawnMap({ ...lines, resting, held: { id, at: lined } });
			},
			show: (next, over, dropped) => {
				const at = next.positions.get(id)!;
				if (!dropped) {
					setHeld({ id, at, area: over });
					return;
				}
				setHeld(null);
				setOpened({ area: over, height });
				arranging.change(id, { position: at });
			},
			cancel: (over) => {
				setHeld(null);
				setOpened({ area: over, height });
			},
		});
	};
	const pan = useDragPan(grab);
	useMapGestures(viewportRef, {
		grab,
		zoomBy: (factor, from, to) => {
			// A drag places its box by the zoom it began at.
			if (held !== null) return;
			const show = () => {
				setPicked({ zoom: allowedZoom(zoom, zoom * factor), frame });
			};
			zoomAround(viewportRef.current!, canvasRef.current!, show, from, to);
		},
	});
	const fit = () => {
		const box = viewportRef.current;
		if (box === null) return;
		const tallest = Math.max(420, window.innerHeight - 320);
		setOpened(null);
		const whole = fitZoom(map, box.clientWidth, tallest);
		setPicked({ zoom: whole, frame: whole });
		box.scrollTo(0, 0);
	};
	return (
		<>
			<div ref={measure} className="flex flex-wrap items-center gap-2.5">
				<LineToggle value={kind} onChange={setKind} />
				<SearchInput
					className="w-[220px]"
					aria-label="Filter resources"
					placeholder="Filter resources"
					value={query}
					onChange={(event) => {
						setQuery(event.target.value);
					}}
					onClear={() => {
						setQuery("");
					}}
				/>
				{regions.length > 1 && (
					<ToggleGroup
						variant="segmented"
						aria-label="Region"
						className="max-w-full overflow-x-auto"
						value={[region]}
						onValueChange={(next: string[]) => {
							if (next[0] !== undefined) setRegion(next[0]);
						}}
					>
						<ToggleGroupItem value={ALL_REGIONS}>All regions</ToggleGroupItem>
						{regions.map((name) => (
							<ToggleGroupItem key={name} value={name}>
								{name}
							</ToggleGroupItem>
						))}
					</ToggleGroup>
				)}
				{filtering && (
					<span className="text-[12.5px] text-fg3">
						{graph.nodes.filter(matches).length} of {graph.nodes.length}
					</span>
				)}
				{arranging !== undefined && (
					<Button
						variant="ghost"
						size="sm"
						className="ml-auto"
						disabled={arranging.reset === undefined}
						onClick={arranging.reset}
					>
						Auto layout
					</Button>
				)}
				<div
					role="group"
					aria-label="Zoom"
					className={cn("flex items-center gap-1", arranging === undefined && "ml-auto")}
				>
					<Button
						variant="ghost"
						size="icon-sm"
						aria-label="Zoom out"
						onClick={() => {
							zoomTo(zoom - ZOOM_STEP);
						}}
					>
						<MinusIcon />
					</Button>
					<span className="w-11 text-center font-mono text-[12px] text-fg3">{Math.round(zoom * 100)}%</span>
					<Button
						variant="ghost"
						size="icon-sm"
						aria-label="Zoom in"
						onClick={() => {
							zoomTo(zoom + ZOOM_STEP);
						}}
					>
						<PlusIcon />
					</Button>
					<Button variant="ghost" size="icon-sm" aria-label="Fit to view" title="Fit to view" onClick={fit}>
						<MaximizeIcon />
					</Button>
				</div>
			</div>
			<div
				ref={viewportRef}
				aria-label="Map"
				role="region"
				className="flex cursor-grab touch-pan-x touch-pan-y overflow-auto rounded-card border border-line bg-panel bg-[radial-gradient(circle,var(--line)_1px,transparent_1.5px)] bg-local bg-size-[20px_20px] select-none active:cursor-grabbing"
				style={{
					height: `clamp(${String(MIN_HEIGHT)}px, ${String(opened?.height ?? Math.ceil(area.height * frame) + 2)}px, ${MAX_HEIGHT})`,
				}}
				{...pan}
			>
				{width > 0 && (
					<OpenOnProblem
						graph={graph}
						layout={{ ...map, ...area }}
						size={CARD_SIZE}
						zoom={zoom}
						className="m-auto shrink-0"
					>
						<MapCanvas
							graph={graph}
							ref={canvasRef}
							layout={{ ...map, ...area }}
							scope={scope}
							known={known ? kind : undefined}
							zoom={zoom}
							details={details}
							matches={matches}
							held={held?.id}
							onPickIcon={
								arranging &&
								((id, icon) => {
									arranging.change(id, { icon });
								})
							}
						/>
					</OpenOnProblem>
				)}
			</div>
			<div className="flex flex-wrap items-center gap-4 text-[12.5px] text-fg3">
				{known && kind === "variables" && <Legend label="Reads variables from" />}
				{known && kind === "traffic" && (
					<>
						<Legend label="Calls" />
						<Legend label="Most calls failing" failing />
					</>
				)}
				{graph.edges.some((edge) => edge.kind === "variables" && isBad(edge)) && (
					<Legend label="Can’t resolve in a region" broken />
				)}
				{status}
				{arranging !== undefined && (
					<>
						<span className="hidden pointer-fine:inline">Drag a resource to move it.</span>
						<span className="pointer-fine:hidden">Press and hold a resource to move it.</span>
					</>
				)}
				<FactChips
					className="ml-auto"
					facts={[
						{ label: "Resources", value: String(graph.nodes.length) },
						...(known ? [{ label: COUNTED[kind], value: String(graph.edges.length) }] : []),
					]}
				/>
			</div>
		</>
	);
}

/** What the lines of each kind are counted as. */
const COUNTED: Record<LineKind, string> = { traffic: "Traffic lines", variables: "References" };

function Legend({ label, broken = false, failing = false }: { label: string; broken?: boolean; failing?: boolean }) {
	return (
		<span className="flex items-center gap-2">
			<svg width={28} height={16} aria-hidden>
				<path
					d="M0 8 H28"
					stroke={broken || failing ? "var(--err)" : "var(--fg4)"}
					strokeWidth={1.4}
					strokeDasharray={broken ? "5 4" : undefined}
				/>
				{failing && <FailingMark x={14} y={8} />}
			</svg>
			{label}
		</span>
	);
}

function MapBody({ scope, envName }: { scope: MapScope; envName: string }) {
	const { graph, linesHidden, linesUnknown, error, referencesError, jobRunsError, refetch } = useServiceMap(scope);
	const { layout: automatic, error: layoutError, retry } = useMapLayout(graph, CARD_SIZE, scope.environmentId);
	const { saved, error: boxesError, refetch: refetchBoxes } = useBoxes(scope.environmentId);
	const { save, clear } = useSaveBoxes(scope.environmentId);
	const [draft, setDraft] = useState(NO_BOXES);
	const [opened, setOpened] = useState<Room | null>(null);
	const [resetting, setResetting] = useState(false);
	const [kind, setKind] = useQueryState("lines", lineKindParser);
	const { ref: seen, onScreen } = useOnScreen();
	const {
		traffic,
		error: trafficError,
		left,
		refetch: refetchTraffic,
	} = useTraffic(scope, graph?.nodes, onScreen && kind === "traffic");
	const writes = useMyScopes().holds(scope.orgId, scope.workspaceId, Scope.WRITE);
	if (error !== null)
		return <ErrorState error={error} what="the service map" rpc={listWorkspaceResources} onRetry={refetch} />;
	if (layoutError !== null) return <PartialError title="Couldn’t draw the map" error={layoutError} onRetry={retry} />;
	const loaded = graph !== undefined && saved !== undefined;
	if (!loaded || automatic === undefined) return <PageLoading />;
	if (graph.nodes.length === 0)
		return (
			<Section>
				<EmptyState
					title={
						<>
							No resources in <InlineCode>{envName}</InlineCode>
						</>
					}
				/>
			</Section>
		);
	const names = new Map(graph.nodes.map(({ id, resource }) => [id, resource.name]));
	// A resource deleted since it was moved has nothing to save.
	const changes: Boxes = new Map([...changesFrom(saved, draft)].filter(([id]) => names.has(id)));
	const boxes = withChanges(saved, changes);
	const placed = positionsOf(boxes, graph.nodes);
	const layout = placed.size === 0 ? automatic : arrange(automatic, placed, graph.edges);
	// The layout can still hold a resource deleted since it was worked out.
	const onMap = new Map([...layout.positions].filter(([id]) => names.has(id)));
	const arranging = {
		change: (id: string, box: Box) => {
			setDraft((current) => {
				const next = withChanges(current, new Map([[id, box]]));
				// Going back to the saved box while a save is on its way is a change from what that save stores.
				return save.isPending ? next : changesFrom(saved, next);
			});
		},
		reset:
			placed.size === 0
				? undefined
				: () => {
						setResetting(true);
					},
	};
	const called = trafficEdges(traffic, graph.nodes);
	const failures = mapFailures({
		kind,
		layout: { error: boxesError, retry: refetchBoxes },
		jobRuns: { error: jobRunsError, retry: refetch },
		references: { error: referencesError, retry: refetch },
		traffic,
		trafficLines: { error: trafficError, retry: refetchTraffic },
	});
	const noReferences = kind === "variables" && !linesUnknown && graph.edges.length === 0;
	const status =
		kind === "traffic" ? (
			<TrafficStatus
				traffic={traffic}
				edges={called}
				left={left}
				drawn={graph.nodes.length}
				failed={trafficError !== null}
				onShowVariables={() => {
					void setKind("variables");
				}}
			/>
		) : (
			<div className="order-last flex w-full flex-col gap-2 empty:hidden">
				{linesHidden && <Notice tone="lock">Lines need read access to the whole workspace.</Notice>}
				{noReferences && (
					<Notice>
						No references yet. A line appears when a variable reads another resource, such as{" "}
						<InlineCode>{"${{ api.PRIVATE_URL }}"}</InlineCode>.
					</Notice>
				)}
			</div>
		);
	return (
		<>
			<FailedReads failures={failures} />
			<div ref={seen} className="flex flex-col gap-[22px]">
				<MapView
					graph={withIcons(graph, boxes)}
					traffic={called}
					kind={kind}
					setKind={(next) => {
						void setKind(next);
					}}
					known={kind === "variables" ? !linesUnknown : traffic?.state === "read"}
					status={status}
					layout={layout}
					scope={scope}
					arranging={writes && boxesError === null ? arranging : undefined}
					opened={opened}
					setOpened={setOpened}
				/>
			</div>
			{changes.size > 0 && (
				<SaveBar
					count={changes.size}
					names={[...changes.keys()].map((id) => names.get(id)!)}
					saveLabel="Save layout"
					saving={save.isPending}
					disabledReason={null}
					onDiscard={() => {
						setDraft(NO_BOXES);
						setOpened(null);
					}}
					onSave={() => {
						const sent = toSend(saved, changes, onMap);
						save.mutate(sent, {
							onSuccess: () => {
								// What was changed again while saving is still unsaved.
								setDraft((current) => changesFrom(withSent(saved, sent), current));
							},
						});
					}}
				/>
			)}
			<ConfirmDialog
				open={resetting}
				title="Go back to the automatic layout?"
				description={
					<>
						Every resource in <InlineCode>{envName}</InlineCode> goes back to its automatic place, for everyone. Unsaved
						moves are discarded. Icons stay.
					</>
				}
				confirmLabel="Auto layout"
				pending={clear.isPending}
				onConfirm={() => {
					clear.mutate(undefined, {
						onSuccess: () => {
							setDraft(withoutPositions);
							setOpened(null);
							setResetting(false);
						},
					});
				}}
				onClose={() => {
					setResetting(false);
				}}
			/>
			<LeaveGuard dirty={changes.size > 0} what="the map’s layout" />
		</>
	);
}

export function ServiceMap() {
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const { active, isLoading } = useEnvironments();
	if (isLoading) return <PageLoading />;
	return (
		<Page>
			<PageHeader title="Service map" />
			{active === undefined ? (
				<NoEnvironments />
			) : (
				<MapBody
					key={active.id}
					scope={{
						orgId: activeOrgId ?? "",
						workspaceId: activeWorkspaceId ?? "",
						environmentId: active.id,
						envSlug: active.slug,
					}}
					envName={active.name}
				/>
			)}
		</Page>
	);
}
