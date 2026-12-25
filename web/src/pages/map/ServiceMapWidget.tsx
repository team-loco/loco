import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { ArrowRightIcon, ChevronRightIcon } from "lucide-react";
import { Link } from "react-router";

import { Button } from "@/components/design/Button";
import { EmptyState } from "@/components/design/EmptyState";
import { ErrorState } from "@/components/design/ErrorState";
import { InlineCode } from "@/components/design/InlineCode";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { serviceMapPath } from "@/lib/routes";
import { trackScroll } from "@/lib/track-scroll";
import type { DashboardScope } from "@/pages/dashboard/widgets";

import { PILL_SPACING, layoutGraph } from "./layout";
import { MapCanvas } from "./MapCanvas";
import { ReferencesError } from "./ReferencesError";
import { useServiceMap } from "./useServiceMap";

const HEIGHT = 280;
/** The most resources the widget draws. */
const LIMIT = 30;

function WidgetBody({ scope }: { scope: DashboardScope }) {
	const { graph, total, linesUnknown, error, referencesError, refetch } = useServiceMap(scope, LIMIT);
	if (error !== null)
		return <ErrorState error={error} what="the service map" rpc={listWorkspaceResources} onRetry={refetch} />;
	if (total !== undefined)
		return <EmptyState title={total > 10_000 ? "More than 10,000 resources" : `${total.toLocaleString()} resources`} />;
	if (graph === undefined) return <Skeleton className="w-full" style={{ height: HEIGHT }} />;
	if (graph.nodes.length === 0)
		return (
			<EmptyState
				title={
					<>
						No resources in <InlineCode>{scope.envName}</InlineCode>
					</>
				}
			/>
		);
	// Drawn at full size so names stay readable; a wider graph scrolls.
	return (
		<>
			{referencesError !== null && (
				<div className="p-2">
					<ReferencesError error={referencesError} onRetry={refetch} />
				</div>
			)}
			<div className="relative">
				<div ref={trackScroll} className="peer overflow-auto" style={{ maxHeight: HEIGHT }}>
					<MapCanvas
						graph={graph}
						layout={layoutGraph(
							graph.nodes.map((node) => node.id),
							graph.edges,
							PILL_SPACING,
						)}
						scope={scope}
						linesHidden={linesUnknown}
						zoom={1}
						compact
					/>
				</div>
				<span
					role="img"
					aria-label="More of the map to the right"
					className="pointer-events-none absolute inset-y-0 right-0 hidden w-12 items-center justify-end bg-linear-to-l from-panel from-30% pr-1 text-fg2 peer-data-[scroll=middle]:flex peer-data-[scroll=start]:flex"
				>
					<ChevronRightIcon className="size-4" />
				</span>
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
