import { MetricCard } from "./MetricCard";
import { Code, ConnectError } from "@connectrpc/connect";
import { useState, type ReactNode } from "react";
import { createQueryOptions, useTransport } from "@connectrpc/connect-query";
import { useQueries, useQuery } from "@tanstack/react-query";
import { parseAsStringLiteral, useQueryStates } from "nuqs";
import { getResource, listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { queryDeploymentBuckets } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import {
	queryMetrics,
	queryRequestMetrics,
} from "@gen/loco/observability/v1/observability-ObservabilityService_connectquery";
import { RocketIcon, ScrollTextIcon } from "lucide-react";
import { Button } from "@/components/design/Button";
import { EmptyHero } from "@/components/design/EmptyHero";
import { ErrorState, PartialError } from "@/components/design/ErrorState";
import { FailedReads } from "@/components/design/FailedReads";
import { InlineCode, withCode } from "@/components/design/InlineCode";
import { Section } from "@/components/design/Page";
import { SegmentedChoice } from "@/components/design/SegmentedChoice";
import { SearchInput } from "@/components/design/SearchInput";
import { ToggleChip } from "@/components/design/ToggleChip";
import { useEnvironments } from "@/hooks/useEnvironment";
import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { failedRead, useHeldError, useHeldReads } from "@/hooks/useHeldError";
import { aroundWindow, resolveWindow, stepSeconds, windowSpan } from "@/lib/obs-time";
import { msToTimestamp } from "@/lib/time";
import { formatCpu, formatMemoryMiB, BYTES_PER_MI, MILLI_PER_CORE } from "@/lib/quantity";
import { MARKER_DEPLOYMENTS } from "@/lib/deploy-markers";
import { formatPercent } from "@/lib/compute-chart";
import { REQUESTS_UNIT, TRAFFIC_METRICS, trafficValue } from "@/lib/traffic";
import { useObs, useObsNow } from "./context";
import { NoTelemetry } from "./NoTelemetry";
import { ViewHeader } from "./ViewHeader";
import { type ChartSeries, type PinAction } from "./MetricChart";
import { MetricActivity } from "./MetricActivity";
import { chartMarkers, deploymentNear } from "./chart-markers";
import { DeploymentDetails } from "./DeploymentDetails";
import { MetricResources } from "./MetricSelectors";
import { RegionFilter } from "@/components/design/RegionFilter";
import { errorPercentSeries, pathLatencySeries, regionalSeries, REGION_LABEL } from "./metric-series";
import { useSeriesColors } from "./series-color";
import { parseQuery, queryError, queryStr, readChoices, withChoice } from "./query";
import { QueryErrorLine } from "./QueryBar";

const REFRESH_MS = 60_000;
/** The most resources a list or deployment request can name. */
const MAX_LISTED = 100;
const PREFS = {
	units: parseAsStringLiteral(["Usage", "% of limit"]).withDefault("Usage"),
	replicas: parseAsStringLiteral(["Total", "Per replica"]).withDefault("Total"),
	comparison: parseAsStringLiteral(["Compare", "Combine"]).withDefault("Compare"),
	percentile: parseAsStringLiteral(["p50", "p95", "p99"]).withDefault("p95"),
	requests: parseAsStringLiteral(["Rate", "Total"]).withDefault("Rate"),
	traffic: parseAsStringLiteral(["Requests", "5xx"]).withDefault("Requests"),
	latency: parseAsStringLiteral(["Combined", "By path"]).withDefault("Combined"),
};
const CHOICES = ["resource", "region"] as const;
function Choice({
	label,
	value,
	choices,
	onChange,
}: {
	label: string;
	value: string;
	choices: string[];
	onChange: (value: string) => void;
}) {
	return (
		<SegmentedChoice
			label={label}
			value={value}
			options={choices.map((choice) => ({ value: choice, label: choice }))}
			onChange={onChange}
			className="flex w-auto grid-cols-none flex-wrap"
		/>
	);
}
export function MetricsView() {
	const { workspaceId, environmentId, environmentLoading, resourcesLoading, tokens, text, setQuery, range, goTo } =
		useObs();
	const { active: environment } = useEnvironments();
	const transport = useTransport();
	const [prefs, setPrefs] = useQueryStates(PREFS, { history: "replace" });
	const [path, setPath] = useState("");
	const [pathInput, setPathInput] = useState("");
	const [deploymentId, setDeploymentId] = useState<string | null>(null);
	const now = useObsNow(REFRESH_MS);
	const { from, to } = resolveWindow(range, now);
	const spanMs = windowSpan(range);
	const endMs = range.kind === "absolute" ? range.to : undefined;
	const query = queryStr(tokens, text);
	const choices = readChoices(query, CHOICES);
	// A query the dropdowns can't write is read whole, so the page treats it as naming no single resource.
	const custom = choices === null;
	const slugs = (choices?.resource ?? []).map((slug) => slug.toLowerCase());
	const regions = choices?.region ?? [];
	const selectedQueries = useQueries({
		queries: slugs.map((slug) => ({
			...createQueryOptions(getResource, { key: { case: "slugKey", value: { workspaceId, slug } } }, { transport }),
			enabled: !resourcesLoading,
			refetchInterval: REFRESH_MS,
		})),
	});
	const selected = selectedQueries.flatMap((q) => (q.data?.resource === undefined ? [] : [q.data.resource]));
	const ready = !environmentLoading && !resourcesLoading;
	const resolving = selectedQueries.some((q) => q.isPending);
	const selectedError = useHeldReads(selectedQueries);
	const selectionReady = !resolving && selectedError === null;
	const resourceIds = selected.map((r) => r.id);
	const single = selected.length === 1;
	const publicSelection = selected.some((resource) =>
		resource.domains.some((domain) => domain.environmentId === environmentId),
	);
	const selectionUnknown = selected.length < slugs.length || selectedError !== null;
	const privateSelection = slugs.length > 0 && !publicSelection;
	const showTraffic = selectionUnknown || !privateSelection;
	const pathGrouping = single && prefs.latency === "By path";
	const pathMode = showTraffic && pathGrouping;
	const visibility = [
		true,
		true,
		showTraffic,
		showTraffic && prefs.traffic === "5xx",
		showTraffic && !pathMode,
		single,
		single,
	];
	const perPod = single && prefs.replicas === "Per replica";
	const combineResources = slugs.length === 0 || prefs.comparison === "Combine";
	const percent = prefs.units === "% of limit";
	const listable = resourceIds.length <= MAX_LISTED;
	const regionQuery = useQuery({
		...createQueryOptions(
			listWorkspaceResources,
			{
				workspaceId,
				environmentId,
				resourceIds: listable ? resourceIds : [],
				pageSize: 1,
				includeFacets: true,
			},
			{ transport },
		),
		enabled: ready && selectionReady,
	});
	const hasResources = (regionQuery.data?.resources.length ?? 0) > 0;
	const noneListed = regionQuery.data?.resources.length === 0;
	const workspaceQuery = useQuery({
		...createQueryOptions(listWorkspaceResources, { workspaceId, pageSize: 1 }, { transport }),
		enabled: noneListed && slugs.length === 0,
	});
	const selectionEnabled = ready && selectionReady;
	const enabled = selectionEnabled && hasResources;
	const selectionLoading = !ready || resolving;
	const pageLoading = selectionLoading || regionQuery.isPending || workspaceQuery.isLoading;
	const common = {
		workspaceId,
		environmentId,
		resourceIds,
		spanMs,
		endMs,
		query,
		byRegion: true,
		readableResources: true,
		combineResources,
		enabled,
	};
	const totalRequests = prefs.traffic === "Requests" && prefs.requests === "Total";
	const definitions = [
		{
			metricName: percent ? "k8s.pod.cpu.limit.utilization" : "k8s.pod.cpu.usage",
			aggregation: percent ? "max" : "avg",
			sumPods: !percent && !perPod,
			byPod: perPod,
		},
		{
			metricName: percent ? "k8s.pod.memory.limit.utilization" : "k8s.pod.memory.working_set",
			aggregation: percent ? "max" : "avg",
			sumPods: !percent && !perPod,
			byPod: perPod,
		},
		{ ...TRAFFIC_METRICS[0], aggregation: totalRequests ? "increase" : "rate" },
		TRAFFIC_METRICS[1],
		{ ...TRAFFIC_METRICS[3], aggregation: prefs.percentile },
		{
			metricName: "k8s.pod.network.io",
			aggregation: "rate",
			attributes: { direction: "receive" },
		},
		{
			metricName: "k8s.pod.network.io",
			aggregation: "rate",
			attributes: { direction: "transmit" },
		},
	];
	const queries = useQueries({
		queries: definitions.map((def, index) =>
			metricsQueryOptions(transport, {
				...common,
				...def,
				enabled: enabled && (visibility[index] ?? false),
				combineResources: perPod && index < 2 ? false : combineResources,
			}),
		),
	});

	const pathQuery = useQuery({
		...createQueryOptions(
			queryRequestMetrics,
			{
				workspaceId,
				environmentId,
				resourceIds: selected[0] ? [selected[0].id] : [],
				startTime: msToTimestamp(from),
				endTime: msToTimestamp(to),
				intervalSeconds: stepSeconds(spanMs),
				query,
				path,
			},
			{ transport },
		),
		enabled: enabled && pathMode,
		refetchInterval: endMs === undefined ? REFRESH_MS : false,
	});
	const paths = [...new Set(pathQuery.data?.buckets.map((bucket) => bucket.path) ?? [])].toSorted();
	const regionNames = [
		...new Set([
			...(regionQuery.data?.facets?.regions.map((r) => r.region) ?? []),
			...queries.flatMap((q) => q.data?.map((s) => s.labels[REGION_LABEL] ?? "") ?? []),
			...(pathQuery.data?.buckets.map((b) => b.region) ?? []),
			...regions,
		]),
	]
		.filter(Boolean)
		.toSorted();
	const colors = useSeriesColors(regionNames);
	const pathColors = useSeriesColors(paths);
	const names = new Map(selected.filter(() => selected.length > 1).map((r) => [r.id, r.name]));
	const series = queries.map((q, i) => {
		let divisor = 1;
		if (i < 2 && percent) divisor = 0.01;
		else if (i === 1) divisor = BYTES_PER_MI;
		return regionalSeries(q.data ?? [], names, colors, divisor);
	});
	const marksDeployments = !custom && listable;
	const deploymentQuery = useQuery({
		...createQueryOptions(
			queryDeploymentBuckets,
			{
				workspaceId,
				environmentId,
				resourceIds,
				startTime: msToTimestamp(from),
				endTime: msToTimestamp(to),
				bucketCount: 200,
				maxDeployments: MARKER_DEPLOYMENTS,
			},
			{ transport },
		),
		enabled: enabled && marksDeployments,
		refetchInterval: endMs === undefined ? REFRESH_MS : false,
	});
	const buckets = deploymentQuery.data?.buckets ?? [];
	const markers = chartMarkers(buckets, now);
	const actions = (t: number): PinAction[] => {
		const result: PinAction[] = [
			{
				key: "logs",
				icon: <ScrollTextIcon />,
				label: "View logs",
				run: () => {
					goTo("logs", { range: aroundWindow(t, now), focusTs: t });
				},
			},
		];
		const deployment = deploymentNear(buckets, t, to - from);
		if (deployment !== undefined)
			result.push({
				key: "deployment",
				icon: <RocketIcon />,
				label: "View deployment",
				run: () => {
					setDeploymentId(deployment.id);
				},
			});
		return result;
	};
	const choose = (key: (typeof CHOICES)[number], values: string[]) => {
		const written = parseQuery(withChoice(custom ? "" : query, key, values));
		setQuery(written.tokens, written.text);
	};
	const clearQuery = () => {
		setQuery([], "");
	};
	const renderCard = (
		index: number,
		title: string,
		unit: string,
		format: (v: number) => string,
		controls?: ReactNode,
		override?: ChartSeries[],
		dependencies: number[] = [],
		total = false,
	) => {
		const results = [queries[index]!, ...dependencies.map((dependency) => queries[dependency]!)];
		return (
			<MetricCard
				title={title}
				series={override ?? series[index] ?? []}
				loading={pageLoading || results.some((result) => result.isLoading && !failedRead(result))}
				failed={results.some(failedRead)}
				from={from}
				to={to}
				unit={unit}
				format={format}
				markers={markers}
				actions={actions}
				controls={controls}
				total={total}
			/>
		);
	};
	const requestUnit = totalRequests ? REQUESTS_UNIT : " req/s";
	const trafficUnit = prefs.traffic === "5xx" ? "%" : requestUnit;
	const latencySeries = pathMode
		? pathLatencySeries(pathQuery.data?.buckets ?? [], prefs.percentile, pathColors)
		: (series[4] ?? []);
	const latencyQuery = pathMode ? pathQuery : queries[4]!;
	const metricQueries = [...queries.filter((_, index) => visibility[index]), ...(pathMode ? [pathQuery] : [])];
	const allMetricsFailed = metricQueries.length > 0 && metricQueries.every((result) => result.isError);
	const queryFailure = metricQueries.find((q) => q.error !== null)?.error ?? null;
	const rejected = queryFailure === null ? null : queryError(queryFailure, query);
	const metricsFetching = metricQueries.some((result) => result.isFetching);
	const metricsRecovered = metricQueries.some((result) => result.isSuccess);
	const metricsError = useHeldError(
		allMetricsFailed ? metricQueries[0]!.error : null,
		metricsFetching && !metricsRecovered,
	);
	const listError = useHeldReads([regionQuery, workspaceQuery]);
	const chartError = useHeldReads(metricQueries);
	const chartFailures = [
		{
			what: prefs.traffic === "Requests" ? "requests" : "server errors",
			reads: [queries[2]!, ...(prefs.traffic === "5xx" ? [queries[3]!] : [])],
			visible: showTraffic,
		},
		{ what: "response time", reads: [latencyQuery], visible: showTraffic },
		{ what: "CPU", reads: [queries[0]!], visible: true },
		{ what: "memory", reads: [queries[1]!], visible: true },
		{ what: "network", reads: [queries[5]!, queries[6]!], visible: single },
	].flatMap(({ what, reads, visible }) => {
		if (!visible || !reads.some(failedRead)) return [];
		const error = reads.find((read) => read.error !== null)?.error ?? chartError;
		return [{ what, error, retry: async () => await Promise.all(reads.map(async (read) => await read.refetch())) }];
	});
	const tooBroad = chartFailures.some(
		({ error }) => error instanceof ConnectError && error.code === Code.FailedPrecondition,
	);
	let selectionError: ReactNode;
	if (selectedError !== null)
		selectionError = (
			<PartialError
				title="Couldn’t load the selected resources"
				error={selectedError}
				onRetry={async () =>
					await Promise.all(selectedQueries.filter((q) => q.error !== null).map(async (q) => await q.refetch()))
				}
			/>
		);
	if (listError !== null) {
		return (
			<>
				<ViewHeader />
				<ErrorState
					error={listError}
					what="resources"
					rpc={listWorkspaceResources}
					onRetry={failedRead(regionQuery) ? regionQuery.refetch : workspaceQuery.refetch}
				/>
			</>
		);
	}
	if (noneListed && !workspaceQuery.isLoading) {
		return (
			<>
				<ViewHeader />
				{workspaceQuery.data?.resources.length === 0 ? (
					<NoTelemetry what="Metrics" />
				) : (
					<EmptyHero
						title={
							slugs.length > 0
								? withCode`Selected resources aren't in ${environment?.name}`
								: withCode`No resources in ${environment?.name}`
						}
					>
						{slugs.length > 0 && (
							<Button variant="outline" onClick={clearQuery}>
								Clear filters
							</Button>
						)}
					</EmptyHero>
				)}
			</>
		);
	}
	const failed = metricsError !== null && rejected === null;
	if (enabled && failed) {
		return (
			<>
				<ViewHeader />
				<ErrorState
					error={metricsError}
					what="metrics"
					rpc={queryMetrics}
					onRetry={async () => await Promise.all(metricQueries.map(async (result) => await result.refetch()))}
				/>
			</>
		);
	}

	const filters = (
		<>
			<div className="flex flex-wrap items-center gap-2">
				<MetricResources
					workspaceId={workspaceId}
					environmentId={environmentId}
					selected={selected}
					ready={ready}
					pending={resolving}
					custom={custom}
					onChange={(resources) => {
						choose(
							"resource",
							resources.map((r) => r.slug),
						);
					}}
				/>
				<RegionFilter
					regions={regionNames}
					selected={regions}
					colors={colors}
					custom={custom}
					onChange={(values) => {
						choose("region", values);
					}}
				/>
				{selected.length > 1 && (
					<Choice
						label="Resource comparison"
						value={prefs.comparison}
						choices={["Combine", "Compare"]}
						onChange={(comparison) =>
							void setPrefs({
								comparison: comparison as typeof prefs.comparison,
							})
						}
					/>
				)}
			</div>
			{custom && (
				<div role="group" aria-label="Metrics query" className="flex min-w-0 items-center gap-2 text-[13px]">
					<span className="shrink-0 text-fg3">Query</span>
					<InlineCode className="min-w-0 break-all">{query}</InlineCode>
					<Button variant="plain-link" onClick={clearQuery}>
						Clear
					</Button>
				</div>
			)}
			{selectionError}
		</>
	);
	if (rejected !== null) {
		return (
			<>
				<ViewHeader />
				{filters}
				{custom ? (
					<QueryErrorLine error={rejected} />
				) : (
					<p role="alert" className="text-sm text-bad-fg">
						Too many resources and regions selected. Deselect some to see metrics.
					</p>
				)}
			</>
		);
	}

	return (
		<>
			<ViewHeader />
			{filters}
			<FailedReads
				failures={chartFailures}
				{...(tooBroad
					? { detail: "The query covers too much data. Shorten the time range or narrow the filters." }
					: {})}
			/>
			{showTraffic && (
				<Section title="Traffic" card={false}>
					<div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
						{renderCard(
							2,
							prefs.traffic === "Requests" ? "Requests" : "Server errors",
							trafficUnit,
							(v) => trafficValue(v, trafficUnit),
							<div className="flex flex-wrap gap-2">
								{prefs.traffic === "Requests" && (
									<Choice
										label="Request display"
										value={prefs.requests}
										choices={["Rate", "Total"]}
										onChange={(requests) =>
											void setPrefs({
												requests: requests as typeof prefs.requests,
											})
										}
									/>
								)}
								<Choice
									label="Traffic metric"
									value={prefs.traffic}
									choices={["Requests", "5xx"]}
									onChange={(traffic) => void setPrefs({ traffic: traffic as typeof prefs.traffic })}
								/>
							</div>,
							prefs.traffic === "5xx" ? errorPercentSeries(series[2] ?? [], series[3] ?? []) : (series[2] ?? []),
							prefs.traffic === "5xx" ? [3] : [],
							totalRequests,
						)}
						<MetricCard
							title="Response time"
							filter={
								pathMode && (
									<form
										className="flex gap-2"
										onSubmit={(event) => {
											event.preventDefault();
											setPath(pathInput);
										}}
									>
										<SearchInput
											className="min-w-0 flex-1 [&_input::-webkit-calendar-picker-indicator]:hidden"
											list="metric-paths"
											aria-label="Filter paths"
											placeholder="Filter paths…"
											value={pathInput}
											onChange={(event) => {
												setPathInput(event.target.value);
											}}
											maxLength={256}
											onClear={() => {
												setPathInput("");
												setPath("");
											}}
										/>
										<datalist id="metric-paths">
											{paths.map((value) => (
												<option key={value} value={value} />
											))}
										</datalist>
										<Button type="submit" variant="outline">
											Apply
										</Button>
									</form>
								)
							}
							series={latencySeries}
							loading={pageLoading || (latencyQuery.isLoading && !failedRead(latencyQuery))}
							failed={failedRead(latencyQuery)}
							from={from}
							to={to}
							unit="ms"
							format={(v) => trafficValue(v, "ms")}
							markers={markers}
							actions={actions}
							controls={
								<div className="flex flex-wrap gap-2">
									<Choice
										label="Latency percentile"
										value={prefs.percentile}
										choices={["p50", "p95", "p99"]}
										onChange={(percentile) =>
											void setPrefs({
												percentile: percentile as typeof prefs.percentile,
											})
										}
									/>
									{single && (
										<ToggleChip
											variant="button"
											pressed={pathGrouping}
											onPressedChange={(pressed) =>
												void setPrefs({
													latency: pressed ? "By path" : "Combined",
												})
											}
										>
											By path
										</ToggleChip>
									)}
								</div>
							}
						/>
					</div>
				</Section>
			)}
			<Section
				title="Compute"
				card={false}
				actions={
					<div className="flex flex-wrap gap-2">
						{percent && <span className="self-center text-[11px] text-fg3">Busiest replica</span>}
						<Choice
							label="Compute units"
							value={prefs.units}
							choices={["Usage", "% of limit"]}
							onChange={(units) => void setPrefs({ units: units as typeof prefs.units })}
						/>
						{single && (
							<Choice
								label="Replica view"
								value={prefs.replicas}
								choices={["Total", "Per replica"]}
								onChange={(replicas) => void setPrefs({ replicas: replicas as typeof prefs.replicas })}
							/>
						)}
					</div>
				}
			>
				<div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
					{renderCard(
						0,
						"CPU",
						percent ? "%" : " vCPU",
						percent ? formatPercent : (v) => formatCpu(v * MILLI_PER_CORE),
					)}
					{renderCard(1, "Memory", percent ? "%" : " MiB", percent ? formatPercent : formatMemoryMiB)}
				</div>
			</Section>
			{single && (
				<Section title="Network & health" card={false}>
					<div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
						{renderCard(
							5,
							"Network",
							" B/s",
							(v) => trafficValue(v, " B/s"),
							undefined,
							[
								...(series[5] ?? []).map((s) => ({
									...s,
									key: `receive-${s.key}`,
									name: `Received · ${s.name}`,
								})),
								...(series[6] ?? []).map((s) => ({
									...s,
									key: `transmit-${s.key}`,
									name: `Sent · ${s.name}`,
									dash: "7 3",
								})),
							],
							[6],
						)}
						<MetricActivity resourceId={selected[0]!.id} regions={regions} from={from} to={to} />
					</div>
				</Section>
			)}
			{deploymentId !== null && (
				<DeploymentDetails
					id={deploymentId}
					onClose={() => {
						setDeploymentId(null);
					}}
				/>
			)}
		</>
	);
}
