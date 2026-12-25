import { listResourceOutputs } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { ArrowRightIcon } from "lucide-react";
import { Link } from "react-router";

import { Button } from "@/components/design/Button";
import { EmptyState } from "@/components/design/EmptyState";
import { ErrorState } from "@/components/design/ErrorState";
import { InlineCode } from "@/components/design/InlineCode";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { useWidth } from "@/hooks/useWidth";
import { serviceMapPath } from "@/lib/routes";
import type { DashboardScope } from "@/pages/dashboard/widgets";

import { PILL_SPACING, fitZoom, layoutGraph } from "./layout";
import { MapCanvas } from "./MapCanvas";
import { useServiceMap } from "./useServiceMap";

const HEIGHT = 280;
const MIN_ZOOM = 0.4;

function WidgetBody({ scope }: { scope: DashboardScope }) {
	const [width, measure] = useWidth();
	const { graph, error, refetch } = useServiceMap(scope.orgId, scope.workspaceId, scope.environmentId);
	if (error !== null)
		return <ErrorState error={error} what="the service map" rpc={listResourceOutputs} onRetry={refetch} />;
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
	const layout = layoutGraph(
		graph.nodes.map((node) => node.id),
		graph.edges,
		PILL_SPACING,
	);
	const zoom = width === 0 ? MIN_ZOOM : Math.max(MIN_ZOOM, fitZoom(layout, width, HEIGHT));
	return (
		<div ref={measure} className="overflow-auto" style={{ height: Math.min(HEIGHT, layout.height * zoom) }}>
			<MapCanvas graph={graph} scope={scope} zoom={zoom} compact />
		</div>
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
