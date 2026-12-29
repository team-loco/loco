import { useQuery as useConnectQuery, useTransport } from "@connectrpc/connect-query";
import { queryDeploymentBuckets } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import { type ListResourceAllocationsResponse } from "@gen/loco/resource/v1/resource_pb";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { useMemo } from "react";

import { FactChips } from "@/components/design/FactChips";
import { failedRead } from "@/hooks/useHeldError";
import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { MARKER_DEPLOYMENTS } from "@/lib/deploy-markers";
import { HOUR_MS } from "@/lib/obs-time";
import { reservationLabel } from "@/lib/reservation";
import { msToTimestamp } from "@/lib/time";
import { TRAFFIC_METRICS, trafficPoints } from "@/lib/traffic";

import type { SharedCellValues } from "./cells";
import { resourceColumns } from "./columns";
import { GroupTable } from "./GroupTable";
import type { ResourceGroup } from "./query";
import type { DraftRow } from "./table";
import { NO_BUCKET_USAGE } from "./useBucketUsage";
import type { ResourceView } from "./useResourceView";

const ROW_BUCKETS = 6;

/** The services matching the view and its service drafts, with their traffic and deployment markers; nothing while there are none. */
export function ServicesGroup({
	view,
	cells,
	group,
	drafts,
}: {
	view: ResourceView;
	cells: SharedCellValues;
	group: ResourceGroup;
	drafts: DraftRow[];
}) {
	const { workspaceId, active, nowMs } = cells;
	const transport = useTransport();
	const columns = useMemo(() => resourceColumns(), []);
	const resourceIds = group.resources.map((resource) => resource.id);
	const traffic = useQuery({
		...metricsQueryOptions(transport, {
			workspaceId,
			environmentId: active?.id ?? "",
			resourceIds: [],
			...TRAFFIC_METRICS[0],
			spanMs: HOUR_MS,
		}),
		enabled: active !== undefined && group.wanted,
	});
	const deployBuckets = useConnectQuery(
		queryDeploymentBuckets,
		{
			workspaceId,
			environmentId: active?.id ?? "",
			resourceIds,
			groupByResource: true,
			startTime: msToTimestamp(nowMs - HOUR_MS),
			endTime: msToTimestamp(nowMs),
			bucketCount: ROW_BUCKETS,
			maxDeployments: MARKER_DEPLOYMENTS,
		},
		{ enabled: active !== undefined && resourceIds.length > 0, placeholderData: keepPreviousData },
	).data?.buckets;
	return (
		<GroupTable
			view={view}
			group={group}
			drafts={drafts}
			columns={columns}
			cells={{
				...cells,
				traffic: {
					points: trafficPoints([traffic.data ?? []]),
					deploys: Map.groupBy(deployBuckets ?? [], (b) => b.resourceId),
					loading: traffic.isLoading && !failedRead(traffic),
					failed: failedRead(traffic),
				},
				buckets: NO_BUCKET_USAGE,
			}}
		/>
	);
}

/** Builds belong to the workspace, so their reservation shows once, beside the per-resource runtime columns. */
export function WorkspaceBuilds({ reservations }: { reservations: ListResourceAllocationsResponse | undefined }) {
	if (reservations === undefined) return null;
	const cpu = reservations.workspaceBuildCpuMillicores;
	const memory = reservations.workspaceBuildMemoryBytes;
	if (cpu === 0n && memory === 0n) return null;
	return (
		<div className="flex flex-wrap items-center gap-2 px-5 py-2 text-[12px] text-fg3" data-slot="workspace-builds">
			Workspace builds
			<FactChips
				facts={[
					{ label: "CPU", value: reservationLabel(cpu, false, reservations.coverage) },
					{ label: "Memory", value: reservationLabel(memory, true, reservations.coverage) },
				]}
			/>
		</div>
	);
}
