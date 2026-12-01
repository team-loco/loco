import { ActivityIcon } from "lucide-react";

import { ErrorCard } from "@/components/ErrorCard";
import { EmptyState } from "@/components/design/EmptyState";
import { InlineCode } from "@/components/design/InlineCode";
import { Page, PageHeader, PageLoading, Section } from "@/components/design/Page";
import { useNow } from "@/hooks/useNow";
import { CONTROL_PLANE, SYSTEM_GROUPS, type SystemScope } from "@/pages/observability/system-metrics";
import { SystemChartCard } from "@/pages/observability/SystemChartCard";
import { PIPELINE_CHARTS } from "@/pages/observability/telemetry-pipeline";
import { PipelineChartCard } from "@/pages/observability/TelemetryPipeline";
import { useSystemCharts } from "@/pages/observability/useSystemCharts";

import { ClusterNodes } from "./ClusterNodes";
import { Fact } from "./ClusterDetail";
import { LastTelemetry } from "./ClusterTable";
import { useTelemetryFreshness } from "./useTelemetryFreshness";

const SPAN_MS = 3_600_000;
const SCOPES: SystemScope[] = [{ attributes: { cluster: CONTROL_PLANE }, regions: [], byRegion: false }];
const NO_NAMES = new Map<string, string>();
const SERVICE_KEYS = new Set(["api", "obs-proxy", "ui"]);
/** The Loco services the control plane runs, and the charts of each one's headroom. */
const SERVICES = SYSTEM_GROUPS.filter((group) => SERVICE_KEYS.has(group.key));
const HEADROOM = new Set(["cpu", "memory", "restarts"]);
const CHARTS = SERVICES.flatMap((group) =>
	group.charts.flatMap((chart) =>
		HEADROOM.has(chart.key) ? [{ group, chart, key: `${group.key}/${chart.key}` }] : [],
	),
);
const QUEUE_FILL = PIPELINE_CHARTS.filter((chart) => chart.key === "queue-fill");
const noActions = () => [];

/** The control plane's nodes, services and collectors, read from the telemetry it stores. */
function ControlPlaneTelemetry() {
	const to = useNow(60_000).getTime();
	const from = to - SPAN_MS;
	const { resultsOf, seriesOf } = useSystemCharts(CHARTS, SCOPES, SPAN_MS, undefined, NO_NAMES);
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
					{QUEUE_FILL.map((chart) => (
						<PipelineChartCard
							key={chart.key}
							chart={chart}
							scopes={SCOPES}
							spanMs={SPAN_MS}
							endMs={undefined}
							from={from}
							to={to}
							clusterNames={NO_NAMES}
							actions={noActions}
						/>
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
			<ErrorCard error={freshness.error} fallbackMessage="Failed to load the control plane" minHeight="min-h-48" />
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
