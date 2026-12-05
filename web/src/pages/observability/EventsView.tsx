import { useListNavigation } from "@/hooks/useListNavigation";
import { useState } from "react";
import { createConnectQueryKey, useQuery } from "@connectrpc/connect-query";
import { keepPreviousData, useQueryClient } from "@tanstack/react-query";
import type { MessageInitShape } from "@bufbuild/protobuf";
import { listEvents as publicListEvents } from "@gen/loco/event/v1/event-EventService_connectquery";
import { listEvents as adminListEvents } from "@gen/loco/admin/v1/event-EventAdminService_connectquery";
import { type EventFilterSchema, type ListEventsRequestSchema } from "@gen/loco/event/v1/event_pb";
import { parseAsString, parseAsStringLiteral, useQueryStates } from "nuqs";
import { Link } from "react-router";
import { PlusIcon } from "lucide-react";

import { Button } from "@/components/design/Button";
import { ErrorState } from "@/components/design/ErrorState";
import { CellText, DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { SearchInput } from "@/components/design/SearchInput";
import { Skeleton } from "@/components/design/Skeleton";
import { Pager } from "@/components/design/Pager";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useEventSubscription } from "@/hooks/useEventSubscription";
import { EventStreamNotice } from "@/components/design/EventStreamNotice";
import { useNow } from "@/hooks/useNow";
import { useHeldError } from "@/hooks/useHeldError";
import { useShownPage, useTokenPage } from "@/hooks/useTokenPage";
import { formatTotal, pageTokensParser, pagingParsers, tokenPageLabel, tokenPager } from "@/lib/paging";
import { resolveWindow } from "@/lib/obs-time";
import { newResourcePath } from "@/lib/routes";
import { agoLabel, msToTimestamp } from "@/lib/time";
import { ENVIRONMENT_EVENT_TYPES, eventInEnvironment, runtimeEvent } from "@/lib/runtime-events";

import { useObs } from "./context";
import { EventDetail } from "./EventDetail";
import { eventItem, producerText, type EventItem, type Severity } from "./events";
import { useCoalescedRefresh } from "@/hooks/useCoalescedRefresh";
import { EventFilters } from "./EventFilters";
import { ObsHero, WidenRangeButton } from "./ObsEmpty";
import { LevelBadge } from "./format";
import { liveTokens, unquoteValue, type FieldKey, type Level, type Token } from "./query";
import { PAGE_SIZES } from "./shared";
import { LiveButton } from "./Toolbar";
import { ViewHeader } from "./ViewHeader";

const DEFAULT_PAGE_SIZE = 25;
// Page tokens sit in the obs view's page parameter, which query and range changes clear.
const EVENTS_PARAMS = {
	page: pageTokensParser,
	size: pagingParsers(PAGE_SIZES, DEFAULT_PAGE_SIZE).size,
	live: parseAsStringLiteral(["0"]),
	event: parseAsString,
};
const NOW_TICK_MS = 30_000;
// With the stream, a burst of new events refreshes the page and the counts at most this often.
const PAGE_REFRESH_MS = 2_000;
const COUNT_REFRESH_MS = 10_000;
const EVENT_KEYS = ["type", "severity", "region", "reason", "producer", "resource"] as const;

type EventMethod = typeof publicListEvents | typeof adminListEvents;

type Show = "all" | "warning" | "error";

const SHOW_TOKENS: Record<Exclude<Show, "all">, Token> = {
	warning: { neg: false, key: "severity", value: "warning" },
	error: { neg: false, key: "severity", value: "error" },
};

export function EventsView({ clusterId = "" }: { clusterId?: string }) {
	const { orgId, workspaceId, resources, resourcesLoading, range, tokens, text, setQuery, installation } = useObs();
	const listEvents = installation ? adminListEvents : publicListEvents;
	const [params, setParams] = useQueryStates(EVENTS_PARAMS, { history: "replace" });
	const live = params.live === null;
	const [openedAt] = useState(Date.now);
	const { active: environment } = useEnvironments(!installation);
	const now = useNow(NOW_TICK_MS);
	const nowMs = now.getTime();

	const windowKey = JSON.stringify([orgId, workspaceId, environment?.id, range]);
	const [window, setWindow] = useState({ key: windowKey, end: openedAt });
	if (window.key !== windowKey) setWindow({ key: windowKey, end: Math.max(window.end, nowMs) });
	const span = resolveWindow(range, window.end);
	const deploymentId = liveTokens("events", tokens, "deployment")[0]?.value ?? "";
	// A deployment fixes the scope: its events keep their own environments and types.
	const followsDeployment = deploymentId !== "";
	const allEventEnvironments = followsDeployment || installation;
	const readEnvironmentId = allEventEnvironments ? "" : (environment?.id ?? "");
	const types = followsDeployment || installation ? [] : ENVIRONMENT_EVENT_TYPES;
	const base = {
		orgId,
		workspaceId,
		...(installation ? { clusterId } : { readableResources: true }),
		deploymentId,
		environmentId: readEnvironmentId,
		types,
		startTime: msToTimestamp(span.from),
		...(range.kind === "absolute" ? { endTime: msToTimestamp(span.to) } : {}),
	};
	const workspaceReady = orgId !== "" && workspaceId !== "" && environment !== undefined;
	const enabled = installation || workspaceReady;
	const chips = EVENT_KEYS.flatMap((key) => liveTokens("events", tokens, key).filter((t) => !t.neg));
	const resourceChips = chips.filter((t) => t.key === "resource");
	const filter = eventFilter(chips, text);
	const page = useTokenPage(listEvents, { ...base, filter, pageSize: params.size }, params.page, {
		enabled,
		placeholderData: keepPreviousData,
	});
	const freshHistory = page.query.isSuccess && page.query.isFetchedAfterMount;
	const historyReady = freshHistory && !page.query.isPlaceholderData;
	const initialCursor = historyReady ? (page.query.data?.streamCursor ?? "") : "";
	const stream = useEventStream({
		orgId,
		workspaceId,
		clusterId,
		installation,
		deploymentId,
		types,
		startTime: span.from,
		endTime: range.kind === "absolute" ? span.to : undefined,
		initialCursor,
		on: live && enabled,
		environmentId: readEnvironmentId,
		onFirstPage: params.page.length === 0,
		filter,
	});
	const facets = useQuery<EventMethod["input"], EventMethod["output"]>(
		listEvents,
		{ ...base, filter: { query: text }, pageSize: 1, includeFacets: true },
		{
			enabled,
			placeholderData: keepPreviousData,
		},
	);
	const counted = { base, resourceChips, text, enabled, method: listEvents };
	const allCount = useSeverityCount(counted, null);
	const warningCount = useSeverityCount(counted, "warning");
	const errorCount = useSeverityCount(counted, "error");
	const names = new Map(resources.map((r) => [r.id, r.slug]));
	const allEnvironments = installation || followsDeployment;
	const items = (page.query.data?.events ?? [])
		.map((e) => ({
			...runtimeEvent(e),
			resourceId: e.resourceId,
			resourceName:
				names.get(e.resourceId) ?? (typeof e.data?.["resource_name"] === "string" ? e.data["resource_name"] : ""),
		}))
		.filter((e) => allEnvironments || eventInEnvironment(e, environment?.id ?? ""))
		.map(eventItem);
	const error = useHeldError(page.query.error ?? facets.error, page.query.isFetching || facets.isFetching);
	const refetch = async () => await Promise.all([page.query.refetch(), facets.refetch()]);
	const show: Show = tokens.some((t) => t.key === "severity" && !t.neg && t.value === "error")
		? "error"
		: tokens.some((t) => t.key === "severity" && !t.neg && t.value === "warning")
			? "warning"
			: "all";

	const pager = tokenPager(params.page, page.nextPageToken, (pages) => {
		if (!page.query.isPlaceholderData) void setParams({ page: pages });
	});
	const shown = useShownPage(
		pager.page,
		tokenPageLabel(pager.page, params.size, items.length, page.total),
		page.query.isPlaceholderData,
	);
	const selKey = params.event;
	const selIdx = selKey !== null ? items.findIndex((x) => x.id === selKey) : -1;
	const selItem = selIdx >= 0 ? items[selIdx] : undefined;
	const select = (key: string | null) => {
		void setParams({ event: key });
	};
	const loading = resourcesLoading || (error === null && page.query.isPending);
	const valueCounts = (key: FieldKey): [string, number][] =>
		(facets.data?.facets.find((f) => f.key === key)?.values ?? []).map((v) => [v.value, v.count]);
	const onListKeyDown = useListNavigation(
		items.map((e) => e.id),
		selItem?.id ?? null,
		select,
	);
	const table = useDataTable("events", {
		columns: eventColumns(nowMs, installation),
		data: items,
		getRowId: (e) => e.id,
	});

	const filters = (
		<>
			<SearchInput
				aria-label="Search events"
				placeholder="Search events"
				className="w-60 max-sm:w-full"
				value={text}
				maxLength={200}
				onChange={(event) => {
					setQuery(tokens, event.target.value);
				}}
				onClear={() => {
					setQuery(tokens, "");
				}}
			/>
			<EventFilters
				tokens={tokens}
				valueCounts={valueCounts}
				deploymentId={deploymentId}
				onChange={(next) => {
					setQuery(next, text);
				}}
			/>
		</>
	);
	const header = (
		<>
			<ViewHeader
				actions={
					<LiveButton
						on={live}
						title={live ? "Pause event stream" : "Stream new events"}
						onToggle={() => {
							void setParams({ live: live ? "0" : null });
						}}
					/>
				}
			/>
			<EventStreamNotice error={stream.error} onRetry={stream.retry} />
		</>
	);

	if (!loading && error !== null) {
		return (
			<>
				{header}
				<div className="flex flex-wrap items-center gap-2">{filters}</div>
				<ErrorState error={error} what="events" rpc={listEvents} onRetry={refetch} />
			</>
		);
	}
	const noEvents = allCount === 0 && chips.length === 0 && text === "";
	if (!loading && noEvents) {
		const hasResources = installation || resources.length > 0;
		return (
			<>
				{header}
				<ObsHero
					view="events"
					title={hasResources ? "No events in this range" : "No events"}
					action={
						hasResources ? (
							<WidenRangeButton />
						) : (
							<Button
								nativeButton={false}
								render={<Link to={newResourcePath(orgId, workspaceId, environment ? { env: environment.slug } : {})} />}
							>
								<PlusIcon />
								New resource
							</Button>
						)
					}
				/>
			</>
		);
	}

	return (
		<>
			{header}
			<div>
				<section aria-label="Events" className="flex min-w-0 flex-col rounded-card bg-panel">
					<div className="flex flex-wrap items-center gap-2.5 px-5 pt-3.5 pb-2.5">
						<ToggleGroup
							variant="segmented"
							aria-label="Show"
							value={[show]}
							onValueChange={(v: string[]) => {
								const rest = tokens.filter((t) => t.key !== "severity");
								const next = v[0];
								setQuery(next === "warning" || next === "error" ? [...rest, SHOW_TOKENS[next]] : rest, text);
							}}
						>
							<ToggleGroupItem value="all" count={countLabel(allCount)}>
								All
							</ToggleGroupItem>
							<ToggleGroupItem value="warning" count={countLabel(warningCount)}>
								Warnings
							</ToggleGroupItem>
							<ToggleGroupItem value="error" count={countLabel(errorCount)}>
								Errors
							</ToggleGroupItem>
						</ToggleGroup>
						{filters}
						{stream.newEvents > 0 && pager.onFirst !== null && (
							<Button variant="ghost" size="sm" onClick={pager.onFirst}>
								{stream.newEvents === 1 ? "1 new event" : `${formatTotal(stream.newEvents)} new events`}
							</Button>
						)}
					</div>
					<DataTable
						table={table}
						label="Events"

						loading={loading}
						skeleton={EVENT_SKELETON}
						skeletonRows={8}
						empty={<div className="px-6 py-7 text-center text-[13px] text-fg3">No events match.</div>}
						activeRowId={selItem?.id ?? null}
						onRowClick={(row) => {
							select(row.id);
						}}
						rowLabel={(row) => row.original.title}
						rowClassName={(row) => row.original.ts > openedAt && "animate-row-flash motion-reduce:animate-none"}
					/>
					<Pager
						{...shown}
						total={items.length}
						pageSizes={PAGE_SIZES}
						pageSize={params.size}
						onPageSize={(size) => {
							void setParams({ size: PAGE_SIZES.find((n) => n === size) ?? null, page: null });
						}}
						onFirst={pager.onFirst}
						onPrev={pager.onPrev}
						onNext={pager.onNext}
					/>
				</section>
				<EventDetail
					onKeyDown={onListKeyDown}
					item={selItem ?? null}
					onPrev={
						selIdx > 0
							? () => {
									select(items[selIdx - 1]?.id ?? null);
								}
							: null
					}
					onNext={
						selIdx < items.length - 1
							? () => {
									select(items[selIdx + 1]?.id ?? null);
								}
							: null
					}
					onClose={() => {
						select(null);
					}}
				/>
			</div>
		</>
	);
}

/**
 * Streams the environment's new events while on. On the first page a burst of events
 * refetches the page at most once per PAGE_REFRESH_MS and the counts at most once per COUNT_REFRESH_MS,
 * one request at a time; on later pages it counts the new events instead of moving rows under the reader.
 */
function useEventStream({
	orgId,
	workspaceId,
	clusterId,
	installation,
	deploymentId,
	types,
	environmentId,
	filter,
	startTime,
	endTime,
	initialCursor,
	on,
	onFirstPage,
}: {
	orgId: string;
	workspaceId: string;
	clusterId: string;
	installation: boolean;
	deploymentId: string;
	types: string[];
	environmentId: string;
	filter: MessageInitShape<typeof EventFilterSchema>;
	startTime: number;
	endTime: number | undefined;
	initialCursor: string;
	on: boolean;
	onFirstPage: boolean;
}) {
	const queryClient = useQueryClient();
	const listEvents = installation ? adminListEvents : publicListEvents;
	const scope = `${clusterId}/${orgId}/${workspaceId}/${deploymentId}/${environmentId}/${startTime}/${endTime ?? ""}`;
	const bounds = {
		startTime: msToTimestamp(startTime),
		...(endTime === undefined ? {} : { endTime: msToTimestamp(endTime) }),
	};
	const key = `${scope}/${JSON.stringify(filter)}`;
	const [viewed, setViewed] = useState({ scope, cursor: "" });

	const invalidate = (counts: boolean) => async () => {
		await queryClient.invalidateQueries({
			queryKey: installation
				? createConnectQueryKey({ schema: adminListEvents, cardinality: "finite" })
				: createConnectQueryKey({ schema: publicListEvents, cardinality: "finite" }),
			predicate: (q) => {
				const input = (
					q.queryKey[1] as
						{ input?: { clusterId?: string; readableResources?: boolean; pageSize?: number } } | undefined
				)?.input;
				if (input === undefined) return false;
				const sameScope = (input.clusterId ?? "") === clusterId && (input.readableResources ?? false) === !installation;
				return sameScope && (input.pageSize === 1) === counts;
			},
		});
	};
	const refreshPage = useCoalescedRefresh(invalidate(false), PAGE_REFRESH_MS, on, key);
	const refreshCounts = useCoalescedRefresh(invalidate(true), COUNT_REFRESH_MS, on, key);
	const subscription = useEventSubscription(
		{
			orgId,
			workspaceId,
			...(installation ? { clusterId } : { readableResources: true }),
			deploymentId,
			environmentId,
			types,
			...bounds,
		},
		on,
		initialCursor,
		() => {
			refreshCounts();
			if (onFirstPage) refreshPage();
		},
		installation,
	);
	const historyReady = initialCursor !== "";
	const firstPageAdvanced = onFirstPage && viewed.cursor !== initialCursor;
	const newScope = viewed.scope !== scope || viewed.cursor === "";
	if (historyReady && (firstPageAdvanced || newScope)) setViewed({ scope, cursor: initialCursor });
	const hasBaseline = viewed.scope === scope && viewed.cursor !== "";
	const countArrivals = on && !onFirstPage && hasBaseline;
	const received = useQuery<EventMethod["input"], EventMethod["output"]>(
		listEvents,
		{
			orgId,
			workspaceId,
			...(installation ? { clusterId } : { readableResources: true }),
			deploymentId,
			environmentId,
			filter,
			types,
			...bounds,
			pageSize: 1,
			includeTotalCount: true,
			afterCursor: viewed.scope === scope ? viewed.cursor : "",
		},
		{ enabled: countArrivals },
	);
	return { ...subscription, newEvents: received.data?.totalCount ?? 0 };
}

/** The events the resource chips keep, of one severity or all, for the severity tabs. */
function useSeverityCount(
	{
		base,
		resourceChips,
		text,
		enabled,
		method,
	}: {
		method: EventMethod;
		base: Omit<MessageInitShape<typeof ListEventsRequestSchema>, "$typeName">;
		resourceChips: Token[];
		text: string;
		enabled: boolean;
	},
	severity: Exclude<Severity, "normal"> | null,
): number | undefined {
	const chips = severity === null ? resourceChips : [...resourceChips, SHOW_TOKENS[severity]];
	return useQuery<EventMethod["input"], EventMethod["output"]>(
		method,
		{ ...base, filter: eventFilter(chips, text), pageSize: 1, includeTotalCount: true },
		{ enabled },
	).data?.totalCount;
}

/** The chips as the API's filter: values of one key are alternatives and different keys all apply. */
function eventFilter(chips: readonly Token[], text = ""): MessageInitShape<typeof EventFilterSchema> {
	const values = (key: string) => chips.filter((t) => t.key === key).map((t) => unquoteValue(t.value));
	return {
		query: text,
		types: values("type"),
		severities: values("severity"),
		regions: values("region"),
		reasons: values("reason"),
		producers: values("producer"),
		resources: values("resource"),
	};
}

function countLabel(count: number | undefined): string | undefined {
	return count === undefined ? undefined : formatTotal(count);
}

const EVENT_SKELETON = (
	<div className="grid w-full grid-cols-[88px_minmax(0,1fr)_150px_96px] items-center gap-x-4">
		<Skeleton className="size-4 rounded-full" />
		<span className="flex flex-col gap-1.5">
			<Skeleton className="h-3 w-[45%]" />
			<Skeleton className="h-2.5 w-[65%]" />
		</span>
		<Skeleton className="h-3 w-[60px]" />
		<Skeleton className="h-3 w-14 justify-self-end" />
	</div>
);

const EVENT_LEVEL: Record<Severity, Level> = { error: "error", warning: "warn", normal: "info" };

function eventColumns(nowMs: number, installation: boolean): DataColumn<EventItem>[] {
	return [
		{
			id: "severity",
			header: "Level",
			size: 88,
			enableResizing: false,
			meta: { label: "Level", fit: true },
			cell: ({ row: { original: e } }) => <LevelBadge level={EVENT_LEVEL[e.severity]} />,
		},
		{
			id: "event",
			header: "Event",
			size: 320,
			meta: { grow: true, primary: true },
			cell: ({ row: { original: e } }) => (
				<span className="flex min-w-0 flex-col gap-0.5">
					<CellText text={e.title} className="text-[13px]" />
					<span className="flex min-w-0 items-baseline gap-2 font-mono text-[11.5px] text-fg3">
						<span className="shrink-0">{producerText(e.event, e.region) + (e.detail === "" ? "" : " ·")}</span>
						<CellText text={e.detail} />
					</span>
				</span>
			),
		},
		{
			id: "resource",
			header: installation ? "Resource / subject" : "Resource",
			size: 160,
			meta: { fit: true, fitMax: 280 },
			cell: ({ row }) => (
				<CellText text={row.original.resourceName || row.original.event.subjectId} className="text-[13px] text-fg2" />
			),
		},
		{
			id: "time",
			header: "Time",
			size: 110,
			meta: { align: "end" },
			cell: ({ row }) => (
				<span className="truncate font-mono text-[12px] whitespace-nowrap text-fg3">
					{agoLabel(row.original.ts, nowMs)}
				</span>
			),
		},
	];
}
