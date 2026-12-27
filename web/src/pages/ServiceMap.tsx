import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { MaximizeIcon, MinusIcon, PlusIcon } from "lucide-react";
import { useRef, useState } from "react";

import { Button } from "@/components/design/Button";
import { EmptyState } from "@/components/design/EmptyState";
import { ErrorState } from "@/components/design/ErrorState";
import { FactChips } from "@/components/design/FactChips";
import { InlineCode } from "@/components/design/InlineCode";
import { Notice } from "@/components/design/Notice";
import { Page, PageHeader, PageLoading, Section } from "@/components/design/Page";
import { SearchInput } from "@/components/design/SearchInput";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useWidth } from "@/hooks/useWidth";
import { matchesFilter, type Graph, type MapNode } from "@/pages/map/graph";
import { CARD_SIZE, fitZoom, type MapLayout } from "@/pages/map/geometry";
import { MapCanvas } from "@/pages/map/MapCanvas";
import { typeLabel } from "@/pages/map/node-kind";
import { OpenOnProblem } from "@/pages/map/OpenOnProblem";
import { useDragPan } from "@/pages/map/useDragPan";
import { useMapLayout } from "@/pages/map/useMapLayout";
import { MapError } from "@/pages/map/MapError";
import { useServiceMap, type MapScope } from "@/pages/map/useServiceMap";

/** The smallest the zoom buttons reach; Fit goes below it to show everything. */
const MIN_ZOOM = 0.3;
/** The smallest zoom the map opens at: names are 13.5px at full size and stay at least 11px. */
const OPENING_ZOOM = 11 / 13.5;
const MAX_ZOOM = 1.5;
const ZOOM_STEP = 0.1;
const ALL_REGIONS = "all";
/** The map's frame follows the height of what it draws, between these. */
const MIN_HEIGHT = 360;
const MAX_HEIGHT = "max(420px, 100svh - 320px)";

/** A zoom one step from `zoom`; below the smallest step, as after Fit, stepping out stays put. */
function stepZoom(zoom: number, step: number): number {
	return Math.max(Math.min(MIN_ZOOM, zoom), Math.min(MAX_ZOOM, zoom + step));
}

function MapView({
	graph,
	layout,
	scope,
	linesUnknown,
}: {
	graph: Graph;
	layout: MapLayout;
	scope: MapScope;
	linesUnknown: boolean;
}) {
	const pan = useDragPan();
	const [query, setQuery] = useState("");
	const [region, setRegion] = useState(ALL_REGIONS);
	const [picked, setPicked] = useState<number | null>(null);
	const [width, measure] = useWidth();
	const viewportRef = useRef<HTMLDivElement>(null);
	const regions = [...new Set(graph.nodes.flatMap((node) => node.regions))].toSorted();
	// A picked region that no box is in any more gives way to all of them.
	if (region !== ALL_REGIONS && !regions.includes(region)) setRegion(ALL_REGIONS);
	const inRegion = region === ALL_REGIONS ? "" : region;
	const matches = (node: MapNode) => matchesFilter(node, typeLabel(node.resource.type), query, inRegion);
	const filtering = query.trim() !== "" || inRegion !== "";
	const zoom = picked ?? (width === 0 ? 1 : Math.max(OPENING_ZOOM, fitZoom(layout, width)));
	const fit = () => {
		const box = viewportRef.current;
		if (box === null) return;
		const tallest = Math.max(420, window.innerHeight - 320);
		setPicked(fitZoom(layout, box.clientWidth, tallest));
		box.scrollTo(0, 0);
	};
	return (
		<>
			<div ref={measure} className="flex flex-wrap items-center gap-2.5">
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
				<div role="group" aria-label="Zoom" className="ml-auto flex items-center gap-1">
					<Button
						variant="ghost"
						size="icon-sm"
						aria-label="Zoom out"
						onClick={() => {
							setPicked(stepZoom(zoom, -ZOOM_STEP));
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
							setPicked(stepZoom(zoom, ZOOM_STEP));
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
				className="flex cursor-grab overflow-auto rounded-card border border-line bg-panel bg-[radial-gradient(circle,var(--line)_1px,transparent_1.5px)] bg-local bg-size-[20px_20px] select-none active:cursor-grabbing"
				style={{
					height: `clamp(${String(MIN_HEIGHT)}px, ${String(Math.ceil(layout.height * zoom) + 2)}px, ${MAX_HEIGHT})`,
				}}
				{...pan}
			>
				{width > 0 && (
					<OpenOnProblem graph={graph} layout={layout} size={CARD_SIZE} zoom={zoom} className="m-auto shrink-0">
						<MapCanvas
							graph={graph}
							layout={layout}
							scope={scope}
							linesHidden={linesUnknown}
							zoom={zoom}
							matches={matches}
						/>
					</OpenOnProblem>
				)}
			</div>
			<div className="flex flex-wrap items-center gap-4 text-[12.5px] text-fg3">
				{!linesUnknown && <Legend label="Reads variables from" />}
				{graph.edges.some((edge) => edge.unresolved.length > 0) && <Legend label="Can’t resolve in a region" broken />}
				<FactChips
					className="ml-auto"
					facts={[
						{ label: "Resources", value: String(graph.nodes.length) },
						...(linesUnknown ? [] : [{ label: "References", value: String(graph.edges.length) }]),
					]}
				/>
			</div>
		</>
	);
}

function Legend({ label, broken = false }: { label: string; broken?: boolean }) {
	return (
		<span className="flex items-center gap-2">
			<svg width={28} height={6} aria-hidden>
				<path
					d="M0 3 H28"
					stroke={broken ? "var(--err)" : "var(--fg4)"}
					strokeWidth={1.4}
					strokeDasharray={broken ? "5 4" : undefined}
				/>
			</svg>
			{label}
		</span>
	);
}

function MapBody({ scope, envName }: { scope: MapScope; envName: string }) {
	const { graph, linesHidden, linesUnknown, error, referencesError, jobRunsError, refetch } = useServiceMap(scope);
	const { layout, error: layoutError, retry } = useMapLayout(graph, CARD_SIZE);
	if (error !== null)
		return <ErrorState error={error} what="the service map" rpc={listWorkspaceResources} onRetry={refetch} />;
	if (layoutError !== null) return <MapError title="Couldn’t draw the map" error={layoutError} onRetry={retry} />;
	if (graph === undefined || layout === undefined) return <PageLoading />;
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
	return (
		<>
			{linesHidden && <Notice tone="lock">Lines need read access to the whole workspace.</Notice>}
			{referencesError !== null && (
				<MapError title="Couldn’t load the lines" error={referencesError} onRetry={refetch} />
			)}
			{jobRunsError !== null && <MapError title="Couldn’t load job runs" error={jobRunsError} onRetry={refetch} />}
			{!linesUnknown && graph.edges.length === 0 && (
				<Notice>
					No references yet. A line appears when a variable reads another resource, such as{" "}
					<InlineCode>{"${{ api.PRIVATE_URL }}"}</InlineCode>.
				</Notice>
			)}
			<MapView graph={graph} layout={layout} scope={scope} linesUnknown={linesUnknown} />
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
				<Section>
					<EmptyState title="No environments yet" />
				</Section>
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
