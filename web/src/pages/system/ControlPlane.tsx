import { ActivityIcon } from "lucide-react";

import { listTelemetryFreshness } from "@gen/loco/cluster/v1/cluster-ClusterAdminService_connectquery";
import { ErrorState } from "@/components/design/ErrorState";
import { EmptyState } from "@/components/design/EmptyState";
import { InlineCode } from "@/components/design/InlineCode";
import { Notice } from "@/components/design/Notice";
import { Page, PageHeader, PageLoading, Section } from "@/components/design/Page";
import { useNow } from "@/hooks/useNow";
import { CONTROL_PLANE } from "@/lib/system";
import {
	API_GROUP,
	CPU_VS_LIMIT,
	DASHBOARD_GROUP,
	MEMORY_VS_LIMIT,
	OBS_PROXY_GROUP,
	RESTARTS,
	type SystemScope,
} from "@/pages/observability/system-metrics";
import { SystemChartCard } from "@/pages/observability/SystemChartCard";
import { QUEUE_FILL } from "@/pages/observability/telemetry-pipeline";
import { PipelineChartCard, usePipelineCharts } from "@/pages/observability/TelemetryPipeline";
import { useSystemCharts } from "@/pages/observability/useSystemCharts";

import { ClusterNodes } from "./ClusterNodes";
import { LastTelemetry } from "./ClusterTable";
import { Fact, SystemTime } from "./shared";
import { useTelemetryFreshness } from "./useTelemetryFreshness";

const SPAN_MS = 3_600_000;
const SCOPE: SystemScope = { attributes: { cluster: CONTROL_PLANE }, query: "", byRegion: false };
const COLLECTOR_CHARTS = [QUEUE_FILL];
const NO_NAMES = new Map<string, string>();
/** The Loco services the control plane runs, and the charts of each one's headroom. */
const SERVICES = [API_GROUP, OBS_PROXY_GROUP, DASHBOARD_GROUP];
const HEADROOM = new Set([CPU_VS_LIMIT, MEMORY_VS_LIMIT, RESTARTS]);
const CHARTS = SERVICES.flatMap((group) =>
	group.charts.flatMap((chart) => (HEADROOM.has(chart) ? [{ group, chart, key: `${group.key}/${chart.key}` }] : [])),
);
const noActions = () => [];

/** The control plane's nodes, services and collectors, read from the telemetry it stores. */
function ControlPlaneTelemetry() {
	const to = useNow(60_000).getTime();
	const from = to - SPAN_MS;
	const { resultsOf, seriesOf } = useSystemCharts(CHARTS, SCOPE, SPAN_MS, undefined, NO_NAMES);
	const collectors = usePipelineCharts(COLLECTOR_CHARTS, SCOPE, SPAN_MS, undefined, NO_NAMES);
	return (
		<>
			<ClusterNodes clusterId={CONTROL_PLANE} />
			{SERVICES.map((group) => (
				<Section key={group.key} title={group.title} card={false}>
					<div className="grid grid-cols-1 gap-3 lg:grid-cols-3">
						{CHARTS.flatMap((entry, index) =>
							entry.group === group
								? [
										<SystemChartCard
											key={entry.key}
											title={entry.chart.title}
											noun={entry.chart.noun}
											unit={entry.chart.unit}
											format={entry.chart.format}
											series={seriesOf(index)}
											results={resultsOf(index)}
											from={from}
											to={to}
											actions={noActions}
										/>,
									]
								: [],
						)}
					</div>
				</Section>
			))}
			<Section title="Collectors" card={false}>
				<div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
					{collectors.map((entry) => (
						<PipelineChartCard key={entry.chart.key} entry={entry} from={from} to={to} actions={noActions} />
					))}
				</div>
			</Section>
		</>
	);
}

/** The control plane as a read-only cluster page; it shows nothing but a notice while Loco stores none of its telemetry. */
export function SystemControlPlane() {
	const freshness = useTelemetryFreshness(CONTROL_PLANE);
	if (freshness.isLoading) return <PageLoading />;
	if (freshness.error !== null) {
		return (
			<ErrorState
				error={freshness.error}
				what="the control plane"
				rpc={listTelemetryFreshness}
				onRetry={freshness.refetch}
			/>
		);
	}
	const own = freshness.data?.clusters.find((c) => c.clusterId === CONTROL_PLANE);
	return (
		<Page>
			<PageHeader title="Control plane" />
			{own?.lastReceivedAt === undefined ? (
				<Section>
					<EmptyState icon={<ActivityIcon />} title="Platform telemetry is off">
						Loco stores no telemetry from the control plane. Turn on <InlineCode>platformTelemetry</InlineCode> in the{" "}
						<InlineCode>loco-control-plane</InlineCode> chart to see its nodes, services and collectors here.
					</EmptyState>
				</Section>
			) : (
				<>
					{own.stale && (
						<Notice
							tone="warn"
							title={
								<>
									No telemetry since <SystemTime ts={own.lastReceivedAt} />
								</>
							}
						>
							The charts below end there. Platform telemetry is off, or the control plane&apos;s collectors cannot reach
							Loco.
						</Notice>
					)}
					<Section title="Details">
						<dl className="m-0 grid grid-cols-[repeat(auto-fill,minmax(240px,1fr))] gap-x-6 gap-y-5 p-5">
							<Fact label="Last telemetry">
								<LastTelemetry freshness={own} error={null} />
							</Fact>
						</dl>
					</Section>
					<ControlPlaneTelemetry />
				</>
			)}
		</Page>
	);
}
