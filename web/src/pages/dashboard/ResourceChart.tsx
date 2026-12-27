import { createQueryOptions, useTransport } from "@connectrpc/connect-query";
import { queryDeploymentBuckets } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import { queryMetrics } from "@gen/loco/observability/v1/observability-ObservabilityService_connectquery";
import { ResourceMetric, type DashboardWidget, type ResourceChartWidget } from "@gen/loco/user/v1/preferences_pb";
import { keepPreviousData, useQueries, useQuery } from "@tanstack/react-query";
import { ArrowRightIcon, RocketIcon, ScrollTextIcon } from "lucide-react";
import { useState } from "react";
import { Link, useNavigate } from "react-router";

import { Button } from "@/components/design/Button";
import { EmptyState } from "@/components/design/EmptyState";
import { ErrorState } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { useOnScreen } from "@/hooks/useOnScreen";
import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { MARKER_DEPLOYMENTS } from "@/lib/deploy-markers";
import { aroundWindow, stepSeconds, windowValues } from "@/lib/obs-time";
import { observabilityPath } from "@/lib/routes";
import { msToTimestamp } from "@/lib/time";
import { chartMarkers, deploymentNear } from "@/pages/observability/chart-markers";
import { DeploymentDetails } from "@/pages/observability/DeploymentDetails";
import { MetricChart, type ChartSeries, type PinAction } from "@/pages/observability/MetricChart";

import {
	CHART_METRICS,
	currentLimit,
	currentValue,
	limitPoints,
	usagePoints,
	type ChartMetric,
} from "./resource-chart";
import { useRange } from "./Totals";
import { useSelection, type Selection } from "./useSelections";
import { widgetSpanMs, type DashboardScope } from "./widgets";
import { WidgetNotes } from "./WidgetNotes";

const HEIGHT = 200;
const MINUTE_MS = 60_000;
const MARKER_BUCKETS = 100;
const LIMIT_COLOR = "color-mix(in oklab, var(--err) 55%, transparent)";

/** One metric of one resource over the widget's range, with its current value and limit. */
export function ResourceChart({
	widget,
	settings,
	scope,
}: {
	widget: DashboardWidget;
	settings: ResourceChartWidget;
	scope: DashboardScope;
}) {
	const { orgId, workspaceId, envSlug } = scope;
	const picked = settings.resourceId !== "";
	const selection = useSelection(workspaceId, picked ? [settings.resourceId] : []);
	const resource = picked ? selection.resources[0] : undefined;
	const metric = CHART_METRICS[settings.metric];
	const { spanMs: dashboardMs, retentionMs } = useRange(scope);
	const spanMs = widgetSpanMs(widget, dashboardMs, retentionMs);
	const href =
		resource &&
		observabilityPath(orgId, workspaceId, "metrics", {
			env: envSlug,
			range: spanMs,
			q: [`resource:${resource.slug}`, ...(settings.region === "" ? [] : [`region:${settings.region}`])].join(" "),
			...(settings.metric === ResourceMetric.ERRORS ? { traffic: "5xx" } : {}),
		});
	let body = <ChartBody settings={settings} scope={scope} metric={metric} spanMs={spanMs} selection={selection} />;
	if (!picked)
		body = <EmptyState title="No resource picked">Pick one in this card’s settings under Customize.</EmptyState>;
	else if (selection.gone)
		body = (
			<EmptyState title="The chosen resource is unavailable">
				It was deleted or you can’t read it. Pick another under Customize.
			</EmptyState>
		);
	return (
		<Section
			title={resource === undefined ? "Resource chart" : `${resource.name} ${metric.name}`}
			meta={<WidgetNotes widget={widget} scope={scope} spanMs={spanMs} />}
			actions={
				href === undefined ? undefined : (
					<Button variant="outline" size="sm" nativeButton={false} render={<Link to={href} />}>
						Open in Metrics
						<ArrowRightIcon />
					</Button>
				)
			}
		>
			{body}
		</Section>
	);
}

function ChartBody({
	settings,
	scope,
	metric,
	spanMs,
	selection,
}: {
	settings: ResourceChartWidget;
	scope: DashboardScope;
	metric: ChartMetric;
	spanMs: number;
	selection: Selection;
}) {
	const { orgId, workspaceId, environmentId, envSlug, nowMs } = scope;
	const transport = useTransport();
	const navigate = useNavigate();
	const { ref, onScreen } = useOnScreen();
	const { retentionMs } = useRange(scope);
	const [deploymentId, setDeploymentId] = useState<string | null>(null);
	const resource = selection.resources[0];
	const known = retentionMs !== undefined && resource !== undefined;
	const enabled = known && onScreen;
	const common = {
		workspaceId,
		environmentId,
		resourceIds: selection.ids,
		spanMs,
		region: settings.region,
		enabled,
	};
	const reads = useQueries({
		queries: metric.reads.map((read) => metricsQueryOptions(transport, { ...common, ...read, combineResources: true })),
	});
	const limits = useQueries({
		queries: (metric.limit === undefined ? [] : [metric.limit]).map((metricName) =>
			metricsQueryOptions(transport, { ...common, metricName, byRegion: true }),
		),
	});
	const stepMs = stepSeconds(spanMs) * 1000;
	const to = Math.max(0, ...reads.map((r) => r.dataUpdatedAt));
	const from = to - spanMs;
	const markersEndMs = Math.ceil(to / MINUTE_MS) * MINUTE_MS;
	const buckets =
		useQuery({
			...createQueryOptions(
				queryDeploymentBuckets,
				{
					workspaceId,
					environmentId,
					resourceIds: selection.ids,
					startTime: msToTimestamp(markersEndMs - spanMs),
					endTime: msToTimestamp(markersEndMs),
					bucketCount: MARKER_BUCKETS,
					maxDeployments: MARKER_DEPLOYMENTS,
				},
				{ transport },
			),
			enabled: enabled && to > 0,
			staleTime: MINUTE_MS,
			placeholderData: keepPreviousData,
		}).data?.buckets ?? [];

	const results = [...reads, ...limits];
	const error = selection.error ?? results.find((r) => r.error !== null)?.error ?? null;
	const line = usagePoints(
		metric,
		reads.map((r) => r.data ?? []),
	);
	const limit = limitPoints(metric, limits[0]?.data ?? []);
	const current = currentValue(line, to, stepMs);
	const limitNow = currentLimit(metric, limits[0]?.data ?? [], to, stepMs);
	const series: ChartSeries[] = [
		{ key: "usage", name: metric.name, color: "var(--series-0)", dashed: false, limits: [], points: line },
		...(limit.length === 0
			? []
			: [{ key: "limit", name: "Limit", color: LIMIT_COLOR, dashed: true, limits: [], points: limit }]),
	];
	const actions = (t: number): PinAction[] => {
		const logs: PinAction = {
			key: "logs",
			icon: <ScrollTextIcon />,
			label: "View logs",
			run: () => {
				void navigate(
					observabilityPath(orgId, workspaceId, "logs", {
						env: envSlug,
						q: [
							`resource:${resource?.slug ?? ""}`,
							...(settings.region === "" ? [] : [`region:${settings.region}`]),
						].join(" "),
						at: t,
						...windowValues(aroundWindow(t, nowMs)),
					}),
				);
			},
		};
		const deployment = deploymentNear(buckets, t, spanMs);
		if (deployment === undefined) return [logs];
		const view: PinAction = {
			key: "deployment",
			icon: <RocketIcon />,
			label: "View deployment",
			run: () => {
				setDeploymentId(deployment.id);
			},
		};
		return [logs, view];
	};

	const answered = reads.every((r) => r.data !== undefined);
	let chart = <Skeleton style={{ height: HEIGHT }} />;
	if (error !== null)
		chart = (
			<ErrorState
				error={error}
				what="metrics"
				rpc={queryMetrics}
				onRetry={async () => await selection.retry(...results.map((r) => r.refetch))}
			/>
		);
	else if (answered && line.length === 0)
		chart = (
			<div className="flex items-center justify-center text-[12px] text-fg3" style={{ height: HEIGHT }}>
				No data in this range
			</div>
		);
	else if (answered)
		chart = (
			<MetricChart
				title={`${resource?.name ?? ""} ${metric.name}`}
				series={series}
				from={from}
				to={to}
				fmt={metric.format}
				highlight={null}
				unit={metric.unit}
				height={HEIGHT}
				markers={chartMarkers(buckets, nowMs)}
				actions={actions}
			/>
		);
	return (
		<div ref={ref} className="flex min-w-0 flex-col gap-2 px-5 pt-4 pb-3.5">
			{current !== undefined && (
				<p className="m-0 flex flex-wrap items-baseline gap-x-2.5">
					<span data-slot="stat-value" className="font-mono text-[23px] leading-tight tracking-tight tabular-nums">
						{metric.format(current)}
					</span>
					<span className="text-[12.5px] text-fg3">
						{metric.note}
						{limitNow === undefined ? "" : `, limit ${metric.format(limitNow)}`}
					</span>
				</p>
			)}
			{chart}
			{deploymentId !== null && (
				<DeploymentDetails
					id={deploymentId}
					onClose={() => {
						setDeploymentId(null);
					}}
				/>
			)}
		</div>
	);
}
