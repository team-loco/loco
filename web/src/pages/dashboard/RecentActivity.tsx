import { ArrowRightIcon, XIcon } from "lucide-react";
import { parseAsStringLiteral, useQueryState } from "nuqs";
import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { useQuery } from "@connectrpc/connect-query";
import { keepPreviousData } from "@tanstack/react-query";
import { listActivity, queryActivityBuckets } from "@gen/loco/activity/v1/activity-ActivityService_connectquery";
import { ActivityState } from "@gen/loco/activity/v1/activity_pb";
import { DeploymentsFilter, type DashboardWidget, type DeploymentsWidget } from "@gen/loco/user/v1/preferences_pb";

import { Button } from "@/components/design/Button";
import { DataTable, useDataTable } from "@/components/design/DataTable";
import { EmptyState } from "@/components/design/EmptyState";
import { PartialError } from "@/components/design/ErrorState";
import { InlineCode } from "@/components/design/InlineCode";
import { Section } from "@/components/design/Page";
import { useHeldReads } from "@/hooks/useHeldError";
import { toastConnectError } from "@/lib/error-handler";
import { useDashboardLayout } from "@/lib/preferences";
import { DAY_MS, msToTimestamp } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { cn } from "@/lib/utils";

import { activityColumns } from "./activity-columns";
import { activityHref, activityPath } from "./activity-links";
import {
	ACTIVITY_LOAD,
	ACTIVITY_TABS,
	TAB_KEYS,
	activityBars,
	activityNoun,
	activityTitle,
	activityWindow,
	barSeries,
	isOpen,
	onlyDeployments,
	pickedBuckets,
	rolloutActivityRows,
	shiftBuckets,
	shownKinds,
	tabCounts,
	tabStates,
	type KindInfo,
	type TabKey,
} from "./activity-rows";
import { ActivityChart, barLabel } from "./ActivityChart";
import { ActivityFilters } from "./ActivityFilters";
import type { Rollout } from "./rollouts";
import { deploysParam, withKinds, type DashboardScope } from "./widgets";
import { WidgetNotes } from "./WidgetNotes";

// Each poll reads ACTIVITY_LOAD events, and deploy events refetch the list as they happen.
const POLL_MS = 10_000;
const IDLE_POLL_MS = 30_000;

// A newer server may send a filter this version does not know.
const OPENS_ON: Partial<Record<DeploymentsFilter, TabKey>> = {
	[DeploymentsFilter.UNSPECIFIED]: "all",
	[DeploymentsFilter.ALL]: "all",
	[DeploymentsFilter.RUNNING]: "succeeded",
	[DeploymentsFilter.IN_PROGRESS]: "progress",
	[DeploymentsFilter.FAILED]: "failed",
};

/** The kinds the widget shows, and the save that changes them. A save in flight shows at once. */
function useShownKinds(widget: DashboardWidget, scope: DashboardScope) {
	const { saved, save } = useDashboardLayout(scope.environmentId);
	const saving = save.isPending ? save.variables : undefined;
	const layout = saving ?? saved;
	const current = saving?.find((w) => w.id === widget.id) ?? widget;
	const kinds = shownKinds(current.settings.case === "deployments" ? current.settings.value.kinds : []);
	const setKinds = (next: KindInfo[]) => {
		if (layout === undefined) return;
		save.mutate(
			layout.map((w) =>
				w.id === widget.id
					? withKinds(
							w,
							next.map((k) => k.kind),
						)
					: w,
			),
			{
				onError: (error) => {
					toastConnectError(error, "Could not save the kinds shown");
				},
			},
		);
	};
	return { kinds, setKinds };
}

export function RecentActivity({
	widget,
	settings,
	scope,
}: {
	widget: DashboardWidget;
	settings: DeploymentsWidget;
	scope: DashboardScope;
}) {
	const { orgId, workspaceId, environmentId, envSlug, envName, nowMs } = scope;
	const navigate = useNavigate();
	const { kinds, setKinds } = useShownKinds(widget, scope);
	const mixed = !onlyDeployments(kinds);
	const parser = parseAsStringLiteral(TAB_KEYS).withDefault(OPENS_ON[settings.filter] ?? "all");
	const [tab, setTab] = useQueryState(deploysParam(widget.id, scope), parser.withOptions({ history: "replace" }));
	const [openId, setOpenId] = useState<string | null>(null);
	const toggle = (rollout: Rollout) => {
		setOpenId((open) => (isOpen(rollout, open) ? null : rollout.deployments[0]!.id));
	};
	const [picked, setPicked] = useState<number | null>(null);
	const pref = useTimePreferences();
	const window = activityWindow(nowMs);
	const selected = picked !== null && picked >= window.startMs ? picked : null;
	const startTime = msToTimestamp(selected ?? window.startMs);
	const endTime = msToTimestamp(selected === null ? window.endMs : selected + window.bucketMs);
	const kindValues = kinds.map((k) => k.kind);
	const listed = useQuery(
		listActivity,
		{
			workspaceId,
			environmentId,
			startTime,
			endTime,
			kinds: kindValues,
			states: tabStates(tab),
			pageSize: ACTIVITY_LOAD,
		},
		{
			placeholderData: keepPreviousData,
			refetchInterval: (q) =>
				q.state.data?.events.some((e) => e.state === ActivityState.IN_PROGRESS) === true ? POLL_MS : IDLE_POLL_MS,
		},
	);
	const pollMs = listed.data?.events.some((e) => e.state === ActivityState.IN_PROGRESS) ? POLL_MS : IDLE_POLL_MS;
	const charted = useQuery(
		queryActivityBuckets,
		{
			workspaceId,
			environmentId,
			startTime: msToTimestamp(window.startMs),
			endTime: msToTimestamp(window.endMs),
			kinds: kindValues,
			bucketCount: window.count,
		},
		{
			meta: { startMs: window.startMs, kinds: kindValues.join() },
			// Kept buckets are numbered from the start of the window they were asked for, and count the kinds asked for.
			placeholderData: (previous, previousQuery) => {
				if (previousQuery?.meta?.["kinds"] !== kindValues.join()) return undefined;
				const from = Number(previousQuery.meta["startMs"]);
				return (
					previous && {
						...previous,
						buckets: shiftBuckets(previous.buckets, (window.startMs - from) / window.bucketMs),
					}
				);
			},
			refetchInterval: pollMs,
		},
	);
	const series = barSeries(kinds);
	const bars = activityBars(charted.data?.buckets ?? [], window, kinds);
	const counts =
		charted.data === undefined ? undefined : tabCounts(pickedBuckets(charted.data.buckets, window, selected));
	const total = counts?.all;
	const rows = rolloutActivityRows(
		listed.data?.events ?? [],
		(listed.data?.nextPageToken ?? "") !== "",
		settings.rows,
		openId,
	);
	const error = useHeldReads([listed, charted]);
	// A failed refresh leaves the loaded rows in place.
	const nothingToShow = listed.data === undefined || rows.length === 0;
	const noRows = total === 0 && rows.length === 0;
	const quietDay = noRows && selected === null;
	const hrefOf = (row: Parameters<typeof activityHref>[0]) => activityHref(row, { orgId, workspaceId, envSlug });
	const table = useDataTable(onlyDeployments(kinds) ? "dashboard-deployments" : "dashboard-activity", {
		columns: activityColumns({
			mixed,
			nowMs,
			hrefOf,
			filtered: ACTIVITY_TABS.find((t) => t.value === tab && t.value !== "all")?.label.toLowerCase(),
			openId,
			onToggle: toggle,
		}),
		data: rows,
		getRowId: (row) => row.id,
	});

	const title = activityTitle(kinds);
	const noun = activityNoun(kinds);
	const actions = (
		<Button
			variant="outline"
			size="sm"
			nativeButton={false}
			render={<Link to={activityPath(orgId, workspaceId, { env: envSlug, kinds, tab, at: selected })} />}
		>
			View all
			<ArrowRightIcon />
		</Button>
	);

	return (
		<Section
			title={title}
			count={total}
			meta={<WidgetNotes widget={widget} scope={scope} />}
			actions={actions}
			filters={
				<ActivityFilters
					kinds={kinds}
					onKinds={setKinds}
					tab={tab}
					onTab={(next) => void setTab(next)}
					counts={counts}
				/>
			}
		>
			{error !== null && nothingToShow ? (
				<div className="p-3">
					<PartialError
						title={`Couldn’t load ${noun}`}
						error={error}
						onRetry={async () => await Promise.all([listed.refetch(), charted.refetch()])}
					/>
				</div>
			) : quietDay ? (
				<EmptyState
					title={
						<>
							No {noun} {mixed ? "in" : "to"} <InlineCode>{envName}</InlineCode> in the last 24 hours
						</>
					}
				/>
			) : (
				<>
					{charted.data !== undefined && (
						<ActivityChart
							bars={bars}
							series={series}
							bucketMs={window.bucketMs}
							spanMs={DAY_MS}
							noun={noun}
							selected={selected}
							onSelect={setPicked}
						/>
					)}
					{selected !== null && (
						<div className="px-3 pt-2">
							<Button
								variant="outline"
								size="sm"
								aria-label={`Show the whole day, not only ${barLabel(selected, window.bucketMs, pref)}`}
								onClick={() => {
									setPicked(null);
								}}
							>
								<span className="font-mono">{barLabel(selected, window.bucketMs, pref)}</span>
								<XIcon />
							</Button>
						</div>
					)}
					<DataTable
						table={table}
						label={title}
						loading={listed.isPending}
						className="[--row-h:66px]"
						onRowClick={(row) => {
							const { original } = row;
							if (original.kind === "deployment" && original.rollout !== undefined) toggle(original.rollout);
							else void navigate(hrefOf(original));
						}}
						rowAction="navigate"
						rowClassName={(row) =>
							cn(
								row.original.kind === "deployment" &&
									row.original.rollout !== undefined &&
									"[&_[data-slot=nav-arrow]]:hidden",
							)
						}
						empty={<EmptyState title={mixed ? "No activity with this status." : "No deployments with this status."} />}
					/>
				</>
			)}
		</Section>
	);
}
