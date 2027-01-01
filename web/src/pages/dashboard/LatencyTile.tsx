import { useTransport } from "@connectrpc/connect-query";
import type { MetricSeries } from "@gen/loco/observability/v1/observability_pb";
import type { DashboardWidget, LatencyWidget } from "@gen/loco/user/v1/preferences_pb";
import { useQueries } from "@tanstack/react-query";

import { DeployMarkers } from "@/components/design/DeployMarkers";
import { FactChips } from "@/components/design/FactChips";
import { Skeleton } from "@/components/design/Skeleton";
import { Sparkline } from "@/components/design/Sparkline";
import { metricsQueryOptions } from "@/hooks/useQueryMetrics";
import { useOnScreen } from "@/hooks/useOnScreen";
import { deployMarkers } from "@/lib/deploy-markers";
import { observabilityPath } from "@/lib/routes";
import { maybeTsMs } from "@/lib/time";
import { changeLabel, trafficParts } from "@/lib/traffic";
import { cn } from "@/lib/utils";
import { choiceTerm } from "@/pages/observability/query";

import { latencyRequests } from "./latency";
import { AboutButton, Breakdown, PLOT, StatCard, useRange, useResources, useTileMarkers, VALUE } from "./Totals";
import { trafficResourceName } from "./traffic-names";
import { useDeletedResourceNames } from "./useDeletedResourceNames";
import { useSelection } from "./useSelections";
import { namedResources, shortSpan, widgetNotes, widgetSpanMs, type DashboardScope } from "./widgets";

function format(ms: number): string {
	const { number, unit } = trafficParts(ms, "ms");
	return `${number} ${unit.trim()}`;
}

/** The one value of a read whose bucket holds the whole range. */
function onlyValue(series: readonly MetricSeries[] | undefined): number | undefined {
	return series?.[0]?.points[0]?.value;
}

/** One percentile per bucket across the window, undefined where nothing was served. */
function buckets(series: readonly MetricSeries[], stepMs: number, startMs: number, endMs: number) {
	const byTime = new Map(series[0]?.points.map((p) => [maybeTsMs(p.timestamp), p.value]));
	const values: (number | undefined)[] = [];
	for (let t = Math.floor(startMs / stepMs) * stepMs; t < endMs; t += stepMs) values.push(byTime.get(t));
	return values;
}

export function LatencyTile({
	widget,
	settings,
	scope,
	growLeft,
}: {
	widget: DashboardWidget;
	settings: LatencyWidget;
	scope: DashboardScope;
	growLeft: boolean;
}) {
	const { orgId, workspaceId, envSlug, nowMs } = scope;
	const transport = useTransport();
	const { ref, onScreen } = useOnScreen();
	const { spanMs: dashboardMs, retentionMs } = useRange(scope);
	const selection = useSelection(scope, namedResources(widget));
	const spanMs = widgetSpanMs(widget, dashboardMs, retentionMs);
	const request = latencyRequests(settings, scope, { spanMs, retentionMs, resourceIds: selection.ids });
	const known = retentionMs !== undefined && selection.ready;
	const enabled = known && onScreen;
	const [total, prior, series, perResource] = useQueries({
		queries: [
			metricsQueryOptions(transport, { ...request.total, enabled }),
			metricsQueryOptions(transport, { ...request.prior, enabled: enabled && request.comparable }),
			metricsQueryOptions(transport, { ...request.series, enabled }),
			metricsQueryOptions(transport, { ...request.perResource, enabled }),
		],
	});
	const failed = (selection.error ?? total.error) !== null || selection.gone;
	const loading = !failed && total.data === undefined;
	const value = onlyValue(total.data);
	const before = request.comparable ? onlyValue(prior.data) : undefined;
	const change = changeLabel(value, before);
	const comparison = change === undefined ? "" : `${change} vs prior ${shortSpan(spanMs)}`;
	const shown = failed || value === undefined ? "—" : format(value);
	const endMs = total.dataUpdatedAt;
	const timeWindow = { startMs: endMs - spanMs, endMs };

	const served = (perResource.data ?? []).filter((s) => s.resourceId !== "");
	const ids = served.map((s) => s.resourceId).toSorted();
	const resources = useResources(workspaceId, ids);
	const gone = resources !== undefined && ids.some((id) => !resources.has(id));
	const deleted = useDeletedResourceNames(orgId, workspaceId, gone);
	const names = new Map([...(resources ?? [])].map(([id, r]) => [id, r.name]));
	const metricsHref = (slugs: readonly string[]) =>
		observabilityPath(orgId, workspaceId, "metrics", {
			env: envSlug,
			range: spanMs,
			percentile: request.percentile,
			q: choiceTerm("resource", slugs) || null,
		});
	const rows = served
		.flatMap((s) => {
			const amount = s.points[0]?.value;
			if (amount === undefined) return [];
			const { name, live } = trafficResourceName(s.resourceId, names, deleted);
			const slug = resources?.get(s.resourceId)?.slug;
			const href = live && slug !== undefined ? metricsHref([slug]) : undefined;
			return [{ id: s.resourceId, name, amount, label: format(amount), href }];
		})
		.toSorted((a, b) => b.amount - a.amount || a.name.localeCompare(b.name));

	const markers = useTileMarkers(scope, {
		resourceIds: selection.ids,
		endMs,
		spanMs,
		enabled: enabled && total.data !== undefined,
	});
	const found = { names: selection.resources.map((r) => r.name), missing: selection.missing };
	const notes = widgetNotes(widget, spanMs, scope.rangeMs, found);
	const answered = !loading && !failed;
	const listed = resources !== undefined && rows.length > 0;
	const label = `Latency, ${request.percentile}`;
	const rose = change?.startsWith("↑") === true;
	return (
		<StatCard
			ref={ref}
			label={label}
			growLeft={growLeft}
			corner={
				<AboutButton label="Latency">
					The time public requests took at the {request.percentile.slice(1)}th percentile.
				</AboutButton>
			}
			ariaLabel={`${label}: ${loading ? "loading" : [shown, failed ? "" : comparison].filter(Boolean).join(", ")}`}
			breakdown={
				answered && listed ? (
					<Breakdown
						rows={rows}
						format={format}
						moreHref={metricsHref(selection.resources.map((r) => r.slug))}
						noun="public resource"
					/>
				) : null
			}
		>
			<FactChips facts={notes} className="min-h-0 overflow-y-auto" />
			{loading ? (
				<>
					<Skeleton className="my-1 h-[30px] w-24 max-w-full" />
					<Skeleton className="h-[14px] w-40 max-w-full" />
				</>
			) : (
				<>
					<span data-slot="stat-value" className={VALUE}>
						{shown}
					</span>
					<span
						className={cn("min-h-lh truncate font-mono text-[11.5px]", rose ? "text-warn" : "text-fg3")}
						title={comparison}
					>
						{failed ? " " : comparison}
					</span>
				</>
			)}
			<div className={PLOT}>
				<Sparkline
					values={loading || failed ? [] : buckets(series.data ?? [], request.stepMs, timeWindow.startMs, endMs)}
					className="absolute inset-0 size-full text-foreground"
				/>
				{answered && <DeployMarkers markers={deployMarkers(markers, timeWindow.startMs, timeWindow.endMs, nowMs)} />}
			</div>
		</StatCard>
	);
}
