import { useQuery } from "@connectrpc/connect-query";
import { keepPreviousData } from "@tanstack/react-query";
import { listDeployments } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import { DeploymentListView, type Deployment } from "@gen/loco/deployment/v1/deployment_pb";

import { PartialError } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { failedRead, useHeldReads } from "@/hooks/useHeldError";
import { limitSteps, type LimitStep, type Sizing } from "@/lib/limit-history";
import {
	BYTES_PER_MI,
	MI_PER_GI,
	MILLI_PER_CORE,
	formatCpu,
	formatMemory,
	parseCpuMilli,
	parseMemMi,
} from "@/lib/quantity";
import { msToTimestamp } from "@/lib/time";

import { RANGE_MS, type MetricRange } from "./metric";
import { RangeToggle } from "./RangeToggle";
import { RegionAverages, useRegionAverages, type AxisScale } from "./RegionAverages";
import { isDeployed, REFRESH_MS, type RegionView } from "./model";
import { ReplicaCells } from "./ReplicaCells";
import { useDeploymentMarkers } from "./useDeploymentMarkers";
import { InlineCode } from "@/components/design/InlineCode";

const CPU_METRIC = "k8s.pod.cpu.usage";
const MEMORY_METRIC = "k8s.pod.memory.working_set";
const WINDOW_DEPLOYMENTS = 200;

const cpuScale = (): AxisScale => ({ divisor: MILLI_PER_CORE, unit: "vCPU", decimals: 3 });
const memoryScale = (limit: number): AxisScale =>
	limit >= MI_PER_GI ? { divisor: MI_PER_GI, unit: "Gi", decimals: 2 } : { divisor: 1, unit: "Mi", decimals: 0 };

type Size = (target: Sizing) => number;

const cpuSize: Size = (target) => parseCpuMilli(target.cpu ?? "");
const memorySize: Size = (target) => parseMemMi(target.memory ?? "");

function regionLimits(regions: RegionView[], charted: readonly Deployment[], size: Size): Map<string, LimitStep[]> {
	return new Map(
		regions.map((region) => {
			const deployments = region.current === undefined ? charted : [...charted, region.current];
			return [region.name, limitSteps(deployments, region.name, size, undefined)];
		}),
	);
}

/** CPU and memory per region over the range, and a cell per replica under them. */
export function MetricsPanel({
	workspaceId,
	environmentId,
	resourceId,
	regions,
	range,
	onRange,
	replicaLogsHref,
	nowMs,
	pendingName,
}: {
	workspaceId: string;
	environmentId: string;
	resourceId: string;
	regions: RegionView[];
	range: MetricRange;
	onRange: (range: MetricRange) => void;
	replicaLogsHref: (replica: string) => string | undefined;
	nowMs: number;
	/** The resource's name while its metrics have yet to show up. */
	pendingName: string | undefined;
}) {
	const deployed = regions.filter(isDeployed);
	const startTime = msToTimestamp(nowMs - RANGE_MS[range]);
	// The deployments created in the chart's window draw its limit steps.
	const windowedRead = useQuery(
		listDeployments,
		{ resourceId, environmentId, startTime, pageSize: WINDOW_DEPLOYMENTS, view: DeploymentListView.FULL },
		{ placeholderData: keepPreviousData, refetchInterval: REFRESH_MS },
	);
	const windowed = windowedRead.data?.deployments ?? [];
	const { markers, read: markersRead } = useDeploymentMarkers({ workspaceId, environmentId, resourceId, range, nowMs });
	const names = deployed.map((r) => r.name);
	const query = {
		regions: names,
		workspaceId,
		environmentId,
		resourceId,
		range,
		enabled: pendingName === undefined,
	};
	const cpu = useRegionAverages({ ...query, metricName: CPU_METRIC });
	const memory = useRegionAverages({ ...query, metricName: MEMORY_METRIC });
	const usage = [...cpu, ...memory];
	const reads = [...usage, windowedRead, markersRead];
	const failed = reads.filter(failedRead);
	const error = useHeldReads(reads);
	const failedRegions = names.filter((_, i) => failedRead(cpu[i]!) || failedRead(memory[i]!));
	const failedWhat = [
		...(failedRegions.length > 0 ? [`metrics for ${failedRegions.join(", ")}`] : []),
		...(failedRead(windowedRead) ? ["the deployments that set the limits"] : []),
		...(failedRead(markersRead) ? ["the deployment markers"] : []),
	];
	const chart = { regions: names, resourceId, range, markers };

	return (
		<Section
			title="Metrics"
			bodyClassName="flex flex-col gap-3 px-4 py-3"
			actions={pendingName === undefined ? <RangeToggle range={range} onRange={onRange} /> : undefined}
		>
			{pendingName !== undefined ? (
				<p className="m-0 py-2 text-[13px] text-fg3">
					CPU and memory show up a couple of minutes after <InlineCode>{pendingName}</InlineCode> first starts.
				</p>
			) : (
				<>
					{failed.length > 0 && (
						<PartialError
							title={`Couldn’t load ${new Intl.ListFormat("en").format(failedWhat)}`}
							error={error}
							onRetry={async () => await Promise.all(failed.map(async (r) => await r.refetch()))}
						/>
					)}
					<div className="grid grid-cols-[repeat(auto-fit,minmax(min(320px,100%),1fr))] gap-7">
						<RegionAverages
							{...chart}
							title="CPU"
							results={cpu}
							unitsPerValue={MILLI_PER_CORE}
							limits={regionLimits(deployed, windowed, cpuSize)}
							format={formatCpu}
							scale={cpuScale}
						/>
						<RegionAverages
							{...chart}
							title="Memory"
							results={memory}
							unitsPerValue={1 / BYTES_PER_MI}
							limits={regionLimits(deployed, windowed, memorySize)}
							format={formatMemory}
							scale={memoryScale}
						/>
					</div>
				</>
			)}
			<div className="grid min-w-0 grid-cols-[max-content_max-content_minmax(0,1fr)] items-start gap-x-4 gap-y-2 border-t border-line2 pt-3.5">
				{deployed.map((r) => (
					<ReplicaCells
						key={r.name}
						workspaceId={workspaceId}
						environmentId={environmentId}
						resourceId={resourceId}
						region={r}
						nowMs={nowMs}
						usageHidden={pendingName !== undefined}
						replicaLogsHref={replicaLogsHref}
					/>
				))}
			</div>
		</Section>
	);
}
