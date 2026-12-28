import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { DashboardWidget, ServiceMapWidget as MapSettings } from "@gen/loco/user/v1/preferences_pb";
import { ArrowRightIcon, ChevronDownIcon, ChevronLeftIcon, ChevronRightIcon, ChevronUpIcon } from "lucide-react";
import { useState } from "react";
import { Link } from "react-router";

import { Button } from "@/components/design/Button";
import { EmptyState } from "@/components/design/EmptyState";
import { ErrorState } from "@/components/design/ErrorState";
import { InlineCode } from "@/components/design/InlineCode";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { useOnScreen } from "@/hooks/useOnScreen";
import { useWidth } from "@/hooks/useWidth";
import { formatTotal } from "@/lib/paging";
import { serviceMapPath, type LineKind } from "@/lib/routes";
import { trackScroll } from "@/lib/track-scroll";
import { useSelection } from "@/pages/dashboard/useSelections";
import type { DashboardScope } from "@/pages/dashboard/widgets";
import { WidgetNotes } from "@/pages/dashboard/WidgetNotes";

import { arrange, shrink } from "./arrange";
import { NO_BOXES, positionsOf } from "./boxes";
import { CARD_SIZE, PILL_SIZE, fitZoom, type MapLayout } from "./geometry";
import { publicIds, withIcons, type Graph } from "./graph";
import { drawnMap } from "./lines";
import { LineToggle } from "./LineToggle";
import { MapCanvas, createDetailsHandle } from "./MapCanvas";
import { OpenOnProblem } from "./OpenOnProblem";
import { MapError } from "./MapError";
import { useBoxes } from "./useBoxes";
import { useDragPan } from "./useDragPan";
import { useMapLayout } from "./useMapLayout";
import { useServiceMap, type MapScope } from "./useServiceMap";
import { trafficEdges, useTraffic } from "./useTraffic";
import { TrafficStatus } from "./TrafficStatus";

const HEIGHT = 280;
/** The most resources the widget draws. */
const LIMIT = 30;
/** The smallest the widget draws: names are 12.5px at full size and stay at least 11px. */
const SMALLEST = 11 / 12.5;

/** The map in its frame, opened on what needs attention and dragged to see the rest. */
function Frame({
	graph,
	layout,
	scope,
	known,
	zoom,
}: {
	graph: Graph;
	layout: MapLayout;
	scope: MapScope;
	known: LineKind | undefined;
	zoom: number;
}) {
	const pan = useDragPan();
	const [details] = useState(createDetailsHandle);
	// A finger scrolls it sideways only, so an upward swipe scrolls the dashboard.
	return (
		<div className="relative">
			<div
				ref={trackScroll}
				aria-label="Map"
				role="region"
				className="peer cursor-grab overflow-auto bg-[radial-gradient(circle,var(--line)_1px,transparent_1.5px)] bg-local bg-size-[20px_20px] select-none active:cursor-grabbing pointer-coarse:overflow-y-hidden"
				style={{ maxHeight: HEIGHT }}
				{...pan}
			>
				<OpenOnProblem graph={graph} layout={layout} size={PILL_SIZE} zoom={zoom} className="w-max min-w-full">
					<MapCanvas graph={graph} layout={layout} scope={scope} known={known} zoom={zoom} details={details} compact />
				</OpenOnProblem>
			</div>
			<span
				role="img"
				aria-label="More of the map to the left"
				className="pointer-events-none absolute inset-y-0 left-0 hidden w-12 items-center bg-linear-to-r from-panel from-30% pl-1 text-fg2 peer-data-[scroll=end]:flex peer-data-[scroll=middle]:flex"
			>
				<ChevronLeftIcon className="size-4" />
			</span>
			<span
				role="img"
				aria-label="More of the map to the right"
				className="pointer-events-none absolute inset-y-0 right-0 hidden w-12 items-center justify-end bg-linear-to-l from-panel from-30% pr-1 text-fg2 peer-data-[scroll=middle]:flex peer-data-[scroll=start]:flex"
			>
				<ChevronRightIcon className="size-4" />
			</span>
			<span
				role="img"
				aria-label="More of the map above"
				className="pointer-events-none absolute inset-x-0 top-0 hidden h-8 justify-center bg-linear-to-b from-panel from-30% text-fg2 peer-data-[scroll-y=end]:flex peer-data-[scroll-y=middle]:flex"
			>
				<ChevronUpIcon className="size-4" />
			</span>
			<span
				role="img"
				aria-label="More of the map below"
				className="pointer-events-none absolute inset-x-0 bottom-0 hidden h-8 items-end justify-center bg-linear-to-t from-panel from-30% text-fg2 peer-data-[scroll-y=middle]:flex peer-data-[scroll-y=start]:flex"
			>
				<ChevronDownIcon className="size-4" />
			</span>
		</div>
	);
}

function WidgetBody({
	scope,
	hidden,
	kind,
	showVariables,
}: {
	scope: DashboardScope;
	hidden: readonly string[];
	kind: LineKind;
	showVariables: () => void;
}) {
	const { graph, total, linesUnknown, error, referencesError, jobRunsError, refetch } = useServiceMap(
		scope,
		LIMIT,
		hidden,
	);
	const { saved, error: boxesError, refetch: refetchBoxes } = useBoxes(scope.environmentId);
	const placed = positionsOf(saved ?? NO_BOXES, graph?.nodes ?? []);
	// Positions are saved for full-size boxes, so a map that has some is laid out at full size and shrunk.
	const size = placed.size > 0 ? CARD_SIZE : PILL_SIZE;
	const drawable = total === undefined && saved !== undefined;
	const { layout: automatic, error: layoutError, retry } = useMapLayout(drawable ? graph : undefined, size);
	const fullSize = automatic?.size.width === CARD_SIZE.width;
	const layout = fullSize ? shrink(arrange(automatic, placed, graph?.edges ?? []), PILL_SIZE) : automatic;
	const [width, measure] = useWidth();
	const { ref: seen, onScreen } = useOnScreen();
	const {
		traffic,
		error: trafficError,
		left,
		refetch: refetchTraffic,
	} = useTraffic(scope, graph?.nodes, onScreen && kind === "traffic");
	if (error !== null)
		return <ErrorState error={error} what="the service map" rpc={listWorkspaceResources} onRetry={refetch} />;
	if (total !== undefined) return <EmptyState title={`${formatTotal(total)} resources`} />;
	if (graph?.nodes.length === 0)
		return (
			<EmptyState
				title={
					<>
						No {hidden.length === 0 ? "resources" : "resources left to draw"} in{" "}
						<InlineCode>{scope.envName}</InlineCode>
					</>
				}
			/>
		);
	if (layoutError !== null)
		return (
			<div className="p-2">
				<MapError title="Couldn’t draw the map" error={layoutError} onRetry={retry} />
			</div>
		);
	const loaded = graph !== undefined && saved !== undefined;
	if (!loaded || layout === undefined) return <Skeleton className="w-full" style={{ height: HEIGHT }} />;
	const called = trafficEdges(traffic, graph.nodes);
	const drawn = drawnMap({
		resting: layout,
		held: null,
		references: graph.edges,
		traffic: called,
		publicIds: publicIds(graph.nodes, scope.environmentId),
		kind,
	});
	const shown: Graph = kind === "variables" ? graph : { nodes: graph.nodes, edges: called };
	const read = kind === "variables" ? !linesUnknown : traffic?.state === "read";
	return (
		<div ref={seen}>
			{boxesError !== null && (
				<div className="p-2">
					<MapError title="Couldn’t load the saved layout" error={boxesError} onRetry={refetchBoxes} />
				</div>
			)}
			{jobRunsError !== null && (
				<div className="p-2">
					<MapError title="Couldn’t load job runs" error={jobRunsError} onRetry={refetch} />
				</div>
			)}
			<div ref={measure}>
				{width > 0 && (
					<Frame
						graph={withIcons(shown, saved)}
						layout={drawn}
						scope={scope}
						known={read ? kind : undefined}
						zoom={Math.max(SMALLEST, fitZoom(drawn, width, HEIGHT))}
					/>
				)}
			</div>
			{kind === "traffic" && (
				<div className="flex flex-col gap-2 p-2">
					<TrafficStatus
						traffic={traffic}
						edges={called}
						left={left}
						drawn={graph.nodes.length}
						error={trafficError}
						onRetry={refetchTraffic}
						onShowVariables={showVariables}
					/>
				</div>
			)}
			{kind === "variables" && referencesError !== null && (
				<div className="p-2">
					<MapError title="Couldn’t load the lines" error={referencesError} onRetry={refetch} />
				</div>
			)}
		</div>
	);
}

export function ServiceMapWidget({
	widget,
	settings,
	scope,
}: {
	widget: DashboardWidget;
	settings: MapSettings;
	scope: DashboardScope;
}) {
	const hidden = useSelection({ workspaceId: scope.workspaceId }, settings.hiddenResourceIds);
	const [kind, setKind] = useState<LineKind>("traffic");
	return (
		<Section
			title="Service map"
			meta={<WidgetNotes widget={widget} scope={scope} selection={hidden} />}
			actions={
				<>
					<LineToggle value={kind} onChange={setKind} />
					<Button
						variant="outline"
						size="sm"
						nativeButton={false}
						render={<Link to={serviceMapPath(scope.orgId, scope.workspaceId, scope.envSlug, kind)} />}
					>
						Open map
						<ArrowRightIcon />
					</Button>
				</>
			}
		>
			<WidgetBody
				scope={scope}
				hidden={settings.hiddenResourceIds}
				kind={kind}
				showVariables={() => {
					setKind("variables");
				}}
			/>
		</Section>
	);
}
