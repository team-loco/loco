import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { ArrowRightIcon, ChevronLeftIcon, ChevronRightIcon } from "lucide-react";
import { Link } from "react-router";

import { Button } from "@/components/design/Button";
import { EmptyState } from "@/components/design/EmptyState";
import { ErrorState } from "@/components/design/ErrorState";
import { InlineCode } from "@/components/design/InlineCode";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { useWidth } from "@/hooks/useWidth";
import { serviceMapPath } from "@/lib/routes";
import { trackScroll } from "@/lib/track-scroll";
import type { DashboardScope } from "@/pages/dashboard/widgets";

import { PILL_SIZE, fitZoom, type MapLayout } from "./geometry";
import type { Graph } from "./graph";
import { MapCanvas } from "./MapCanvas";
import { OpenOnProblem } from "./OpenOnProblem";
import { ReferencesError } from "./ReferencesError";
import { useDragPan } from "./useDragPan";
import { useMapLayout } from "./useMapLayout";
import { useServiceMap, type MapScope } from "./useServiceMap";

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
	linesHidden,
	zoom,
}: {
	graph: Graph;
	layout: MapLayout;
	scope: MapScope;
	linesHidden: boolean;
	zoom: number;
}) {
	const pan = useDragPan();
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
					<MapCanvas graph={graph} layout={layout} scope={scope} linesHidden={linesHidden} zoom={zoom} compact />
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
		</div>
	);
}

function WidgetBody({ scope }: { scope: DashboardScope }) {
	const { graph, total, linesUnknown, error, referencesError, refetch } = useServiceMap(scope, LIMIT);
	const layout = useMapLayout(total === undefined ? graph : undefined, PILL_SIZE);
	const [width, measure] = useWidth();
	if (error !== null)
		return <ErrorState error={error} what="the service map" rpc={listWorkspaceResources} onRetry={refetch} />;
	if (total !== undefined)
		return <EmptyState title={total > 10_000 ? "More than 10,000 resources" : `${total.toLocaleString()} resources`} />;
	if (graph?.nodes.length === 0)
		return (
			<EmptyState
				title={
					<>
						No resources in <InlineCode>{scope.envName}</InlineCode>
					</>
				}
			/>
		);
	if (graph === undefined || layout === undefined) return <Skeleton className="w-full" style={{ height: HEIGHT }} />;
	return (
		<>
			{referencesError !== null && (
				<div className="p-2">
					<ReferencesError error={referencesError} onRetry={refetch} />
				</div>
			)}
			<div ref={measure}>
				{width > 0 && (
					<Frame
						graph={graph}
						layout={layout}
						scope={scope}
						linesHidden={linesUnknown}
						zoom={Math.max(SMALLEST, fitZoom(layout, width, HEIGHT))}
					/>
				)}
			</div>
		</>
	);
}

export function ServiceMapWidget({ scope }: { scope: DashboardScope }) {
	return (
		<Section
			title="Service map"
			actions={
				<Button
					variant="outline"
					size="sm"
					nativeButton={false}
					render={<Link to={serviceMapPath(scope.orgId, scope.workspaceId, scope.envSlug)} />}
				>
					Open map
					<ArrowRightIcon />
				</Button>
			}
		>
			<WidgetBody scope={scope} />
		</Section>
	);
}
