import { useTransport } from "@connectrpc/connect-query";
import { useQueries } from "@tanstack/react-query";
import { FolderOpenIcon } from "lucide-react";
import { parseAsString, parseAsStringLiteral, useQueryStates } from "nuqs";

import { Button } from "@/components/design/Button";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { NEEDS_WRITE } from "@/hooks/useMyScopes";
import { BUCKET_METRICS } from "@/lib/bucket";
import { formatCount } from "@/lib/format";
import { HOUR_MS } from "@/lib/obs-time";
import { formatBytes } from "@/lib/traffic";

import { latestGauge } from "./bucket-metrics";
import { ObjectBrowser } from "./ObjectBrowser";
import { folderPath } from "./object-path";
import type { BucketSectionProps } from "./section-props";

const OBJECT_PARAMS = {
	browse: parseAsStringLiteral(["1"] as const),
	path: parseAsString,
	obj: parseAsString,
};

const GAUGE_SPAN_MS = 6 * HOUR_MS;

/** The bucket's object count and size from its usage report, or why there is none. */
function useGate(resource: BucketSectionProps["resource"], environmentId: string) {
	const transport = useTransport();
	const [size, objects] = useQueries({
		queries: [BUCKET_METRICS.sizeBytes, BUCKET_METRICS.objects].map((metricName) =>
			metricsQueryOptions(transport, {
				workspaceId: resource.workspaceId,
				environmentId,
				resourceIds: [resource.id],
				spanMs: GAUGE_SPAN_MS,
				metricName,
				aggregation: "avg",
			}),
		),
	});
	return {
		loading: size?.isLoading === true || objects?.isLoading === true,
		sizeBytes: latestGauge(size?.data),
		objects: latestGauge(objects?.data),
	};
}

function gateTitle(count: number | undefined, sizeBytes: number | undefined): string {
	if (count === undefined || sizeBytes === undefined) return "Object counts aren't available yet";
	if (count === 0) return "No objects yet";
	return `${formatCount(count)} ${count === 1 ? "object" : "objects"}, ${formatBytes(sizeBytes)}`;
}

/** The bucket's objects: its size and count until you ask, then one folder at a time. */
export function ObjectsSection({ resource, environmentId, canWrite }: BucketSectionProps) {
	const [{ browse, path, obj }, setParams] = useQueryStates(OBJECT_PARAMS, { history: "replace" });
	const gate = useGate(resource, environmentId);
	const folder = folderPath(path);
	const listing = browse !== null && canWrite;
	const empty = gate.objects === 0;
	const close = (
		<Button
			variant="ghost"
			size="sm"
			onClick={() => {
				void setParams({ browse: null, path: null, obj: null });
			}}
		>
			Close
		</Button>
	);
	return (
		<Section title="Objects" actions={listing ? close : undefined} bodyClassName="overflow-hidden">
			{listing ? (
				<ObjectBrowser
					key={folder}
					resource={resource}
					environmentId={environmentId}
					path={folder}
					objectKey={obj}
					onPath={(next) => {
						void setParams({ path: next === "" ? null : next, obj: null });
					}}
					onObject={(key) => {
						void setParams({ obj: key });
					}}
				/>
			) : (
				<div className="flex flex-wrap items-center gap-x-6 gap-y-3 px-5 py-4">
					<div className="flex min-w-0 flex-1 basis-[280px] flex-col gap-1">
						{gate.loading ? (
							<Skeleton className="h-5 w-44" />
						) : (
							<span className="text-[14px] font-medium">{gateTitle(gate.objects, gate.sizeBytes)}</span>
						)}
						<span className="text-[13px] text-fg3">
							{empty
								? "Write from a resource that references the bucket's variables."
								: "Listing reads the bucket, so it waits until you ask. It loads one folder at a time."}
						</span>
					</div>
					<Button
						disabled={!canWrite}
						title={canWrite ? undefined : NEEDS_WRITE}
						onClick={() => {
							void setParams({ browse: "1" });
						}}
					>
						<FolderOpenIcon />
						Browse objects
					</Button>
				</div>
			)}
		</Section>
	);
}
