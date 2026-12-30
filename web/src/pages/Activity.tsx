import { useState } from "react";
import { useQueryStates } from "nuqs";
import { useNavigate } from "react-router";
import { useQuery } from "@connectrpc/connect-query";
import { keepPreviousData } from "@tanstack/react-query";
import { listActivity, queryActivityBuckets } from "@gen/loco/activity/v1/activity-ActivityService_connectquery";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";

import { DataTable, useDataTable } from "@/components/design/DataTable";
import { EmptyState } from "@/components/design/EmptyState";
import { PartialError } from "@/components/design/ErrorState";
import { useHeldReads } from "@/hooks/useHeldError";
import { Page, PageHeader, PageLoading, Section } from "@/components/design/Page";
import { Pager } from "@/components/design/Pager";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useNow } from "@/hooks/useNow";
import { useShownPage, useTokenPage } from "@/hooks/useTokenPage";
import { tokenPageLabel, tokenPager } from "@/lib/paging";
import { msToTimestamp } from "@/lib/time";
import { activityColumns } from "@/pages/dashboard/activity-columns";
import { ACTIVITY_RANGES, activityHref, activityParsers, type ActivityRange } from "@/pages/dashboard/activity-links";
import {
	ACTIVITY_KINDS,
	activityBars,
	activityNoun,
	activityWindow,
	barSeries,
	keptBuckets,
	kindsFromKeys,
	onlyDeployments,
	pickedBuckets,
	plainRows,
	pollFor,
	tabCounts,
	tabStates,
	type KindInfo,
	type TabKey,
} from "@/pages/dashboard/activity-rows";
import { ActivityChart } from "@/pages/dashboard/ActivityChart";
import { ActivityFilters } from "@/pages/dashboard/ActivityFilters";

const PAGE_SIZES = [25, 50, 100] as const;
const POLL_MS = 5000;
const IDLE_POLL_MS = 15_000;

export function Activity() {
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const { active, isLoading } = useEnvironments();
	if (isLoading) return <PageLoading />;
	if (active === undefined)
		return (
			<Page>
				<PageHeader title="Activity" />
				<Section>
					<EmptyState title="No environments yet" />
				</Section>
			</Page>
		);
	return <History key={active.id} orgId={activeOrgId ?? ""} workspaceId={activeWorkspaceId ?? ""} env={active} />;
}

function History({ orgId, workspaceId, env }: { orgId: string; workspaceId: string; env: Environment }) {
	const nowMs = useNow(60_000).getTime();
	const navigate = useNavigate();
	const [params, setParams] = useQueryStates(activityParsers, { history: "replace" });
	const kinds = kindsFromKeys(params.kinds) ?? ACTIVITY_KINDS;
	const { tab } = params;
	const spanMs = ACTIVITY_RANGES[params.range];
	const window = activityWindow(nowMs, spanMs);
	// A picked bar belongs to the range it was picked in.
	const onGrid =
		params.at !== null && params.at >= window.startMs && (params.at - window.startMs) % window.bucketMs === 0;
	const selected = onGrid ? params.at : null;
	const [size, setSize] = useState<number>(PAGE_SIZES[0]);
	const [tokens, setTokens] = useState<string[]>([]);
	const kindValues = kinds.map((k) => k.kind);
	const history = useTokenPage(
		listActivity,
		{
			workspaceId,
			environmentId: env.id,
			startTime: msToTimestamp(selected ?? window.startMs),
			endTime: msToTimestamp(selected === null ? window.endMs : selected + window.bucketMs),
			kinds: kindValues,
			states: tabStates(tab),
			pageSize: size,
		},
		tokens,
		{
			placeholderData: keepPreviousData,
			refetchInterval: (q) => pollFor(q.state.data?.events, POLL_MS, IDLE_POLL_MS),
		},
		undefined,
		() => {
			setTokens([]);
		},
	);
	const charted = useQuery(
		queryActivityBuckets,
		{
			workspaceId,
			environmentId: env.id,
			startTime: msToTimestamp(window.startMs),
			endTime: msToTimestamp(window.endMs),
			kinds: kindValues,
			bucketCount: window.count,
		},
		{ ...keptBuckets(window, kindValues), refetchInterval: IDLE_POLL_MS },
	);
	const events = history.query.data?.events ?? [];
	const error = useHeldReads([history.query, charted]);
	const mixed = !onlyDeployments(kinds);
	const noun = activityNoun(kinds);
	const counts =
		charted.data === undefined ? undefined : tabCounts(pickedBuckets(charted.data.buckets, window, selected));
	const hrefOf = (row: Parameters<typeof activityHref>[0]) =>
		activityHref(row, { orgId, workspaceId, envSlug: env.slug });
	const table = useDataTable("workspace-activity", {
		columns: activityColumns({ mixed, nowMs, hrefOf }),
		data: plainRows(events),
		getRowId: (row) => row.id,
	});
	const pager = tokenPager(tokens, history.nextPageToken, (next) => {
		if (!history.query.isPlaceholderData) setTokens(next ?? []);
	});
	const shown = useShownPage(
		pager.page,
		tokenPageLabel(pager.page, size, events.length, history.total),
		history.query.isPlaceholderData,
	);
	const change = (next: Partial<{ kinds: KindInfo[]; tab: TabKey; at: number | null; range: ActivityRange }>) => {
		setTokens([]);
		void setParams({
			...(next.kinds === undefined ? {} : { kinds: next.kinds.map((k) => k.key) }),
			...(next.tab === undefined ? {} : { tab: next.tab }),
			...("at" in next ? { at: next.at ?? null } : {}),
			...(next.range === undefined ? {} : { range: next.range }),
		});
	};
	const filters = (
		<ActivityFilters
			kinds={kinds}
			onKinds={(next) => {
				change({ kinds: next });
			}}
			tab={tab}
			onTab={(next) => {
				change({ tab: next });
			}}
			counts={counts}
		/>
	);
	return (
		<Page>
			<PageHeader
				title="Activity"
				actions={
					<ToggleGroup
						variant="segmented"
						aria-label="Time range"
						value={[params.range]}
						onValueChange={(next: string[]) => {
							const range = Object.keys(ACTIVITY_RANGES).find((r): r is ActivityRange => r === next[0]);
							if (range !== undefined) change({ range });
						}}
					>
						{Object.keys(ACTIVITY_RANGES).map((range) => (
							<ToggleGroupItem key={range} value={range}>
								{range}
							</ToggleGroupItem>
						))}
					</ToggleGroup>
				}
			/>
			<Section filters={filters}>
				{error !== null && (
					<div className="p-3">
						<PartialError
							title={`Couldn’t load ${noun}`}
							error={error}
							onRetry={async () => await Promise.all([history.query.refetch(), charted.refetch()])}
						/>
					</div>
				)}
				{error !== null && events.length === 0 ? null : (
					<>
						{charted.data !== undefined && (
							<ActivityChart
								bars={activityBars(charted.data.buckets, window, kinds)}
								series={barSeries(kinds)}
								bucketMs={window.bucketMs}
								spanMs={spanMs}
								noun={noun}
								selected={selected}
								onSelect={(at) => {
									change({ at });
								}}
							/>
						)}
						<DataTable
							table={table}
							label="Activity"
							loading={history.query.isPending}
							className="[--row-h:66px]"
							onRowClick={(row) => {
								void navigate(hrefOf(row.original));
							}}
							rowAction="navigate"
							empty={
								<EmptyState title={tab === "all" ? `No ${noun} in this time range.` : `No ${noun} with this status.`} />
							}
						/>
						<Pager
							total={events.length}
							pageSizes={PAGE_SIZES}
							pageSize={size}
							onPageSize={(next) => {
								setSize(next);
								setTokens([]);
							}}
							{...shown}
							onFirst={pager.onFirst}
							onPrev={pager.onPrev}
							onNext={pager.onNext}
							loading={history.query.isFetching}
						/>
					</>
				)}
			</Section>
		</Page>
	);
}
