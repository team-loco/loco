import { useQuery } from "@connectrpc/connect-query";
import { keepPreviousData } from "@tanstack/react-query";
import { useNow } from "@/hooks/useNow";
import { useListNavigation } from "@/hooks/useListNavigation";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { listTraces } from "@gen/loco/observability/v1/observability-ObservabilityService_connectquery";
import { TraceOrder, TraceStatus, type TraceSummary } from "@gen/loco/observability/v1/observability_pb";
import { type ReactNode, useCallback, useEffect, useState } from "react";
import { functionalUpdate } from "@tanstack/react-table";
import { ArrowRightIcon, GlobeIcon, ZoomOutIcon } from "lucide-react";
import { parseAsArrayOf, parseAsString, parseAsStringLiteral, useQueryStates } from "nuqs";

import { PartialError } from "@/components/design/ErrorState";
import { Button } from "@/components/design/Button";
import { CellText, type DataColumn, DataTable, useDataTable } from "@/components/design/DataTable";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";
import { ErrorState } from "@/components/design/ErrorState";
import { StatusBadge } from "@/components/design/StatusBadge";
import { Section } from "@/components/design/Page";
import { Pager } from "@/components/design/Pager";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { useGetTrace } from "@/hooks/useGetTrace";
import { retrying, useHeldError } from "@/hooks/useHeldError";
import { useHeldWhileClosed } from "@/hooks/useHeldWhileClosed";
import { observabilityMethod, scopedRequest, scopeReady as canRun } from "@/hooks/observability-scope";
import { useShownPage, useTokenPage } from "@/hooks/useTokenPage";
import { useTraceBuckets } from "@/hooks/useTraceBuckets";
import { attributeGroup } from "@/lib/attribute-groups";
import { getErrorMessage, isUnimplemented } from "@/lib/error-handler";
import { formatCount } from "@/lib/format";
import { type TimeWindow, WINDOW_PARSERS, resolveWindow, windowValues } from "@/lib/obs-time";
import { pageTokensParser, pagingParsers, tokenPageLabel, tokenPager } from "@/lib/paging";
import { formatClock, formatDateTime, formatIsoDate, msToTimestamp } from "@/lib/time";
import { cn } from "@/lib/utils";

import { ATTRIBUTE_PREFIX, type ColumnWidths, widthsParser } from "./columns";
import { useObs } from "./context";
import { NoMatches, ObsHero, WidenRangeButton } from "./ObsEmpty";
import { type FieldKey, QUERY_PARSERS, queryError, queryStr, sameToken } from "./query";
import { QueryBar, QueryErrorLine } from "./QueryBar";
import { PAGE_SIZES } from "./shared";
import { TraceDrawer } from "./TraceDrawer";
import { bucketSeconds } from "./trace-overview";
import { TraceOverview } from "./TraceOverview";
import { TraceSetup } from "./TraceSetup";
import { traceIdentity } from "./trace-service";
import { ViewHeader } from "./ViewHeader";
import { TRACE_ID_PATTERN, durationLabel, spansMayArrive, summarizeTrace, timestampMs } from "./traces";

const SORT_IDS = ["duration", "operation", "resource", "status", "spans"] as const;
const DEFAULT_PAGE_SIZE = 25;
// Every standard column but the root span, which always shows.
const STANDARD_COLUMNS = ["when", "status", "resource", "duration", "spans"];
// Page tokens sit in the obs view's page parameter, which query and range changes clear.
const TRACES_PARAMS = {
	live: parseAsStringLiteral(["1"]),
	traceCols: parseAsArrayOf(parseAsString).withDefault(STANDARD_COLUMNS),
	page: pageTokensParser,
	size: pagingParsers(PAGE_SIZES, DEFAULT_PAGE_SIZE).size,
	...WINDOW_PARSERS,
	...QUERY_PARSERS,
	sort: parseAsStringLiteral(SORT_IDS),
	dir: parseAsStringLiteral(["asc"]),
	trace: parseAsString.withDefault(""),
	span: parseAsString,
	widths: widthsParser,
};
const ERROR_TOKEN = { neg: false, key: "status" as const, value: "error" };
const ARRIVAL_POLL_MS = 5000;

type SortId = (typeof SORT_IDS)[number];
const START_TIME = "when";
const TRACE_ORDERS: Record<SortId, TraceOrder> = {
	duration: TraceOrder.DURATION,
	operation: TraceOrder.OPERATION,
	resource: TraceOrder.RESOURCE,
	status: TraceOrder.STATUS,
	spans: TraceOrder.SPAN_COUNT,
};

export function TracesView() {
	const { range } = useObs();
	// Lives above the session, which remounts when a zoom changes the range.
	const [zoomPrev, setZoomPrev] = useState<TimeWindow | null>(null);
	return <TraceSession key={JSON.stringify(range)} zoomPrev={zoomPrev} setZoomPrev={setZoomPrev} />;
}

function TraceSession({
	zoomPrev,
	setZoomPrev,
}: {
	zoomPrev: TimeWindow | null;
	setZoomPrev: (zoom: TimeWindow | null) => void;
}) {
	const timePref = useTimePreferences();
	const {
		workspaceId,
		installation,
		environmentId,
		environmentLoading,
		resources,
		resourcesLoading,
		scopedResourceIds,
		resourceById,
		range,
		tokens,
		text,
		setQuery,
		setRange,
		refreshedAt,
	} = useObs();
	const [params, setParams] = useQueryStates(TRACES_PARAMS);
	const [pickerOpen, setPickerOpen] = useState(false);
	const [suggesting, setSuggesting] = useState(false);
	const visibleColumns = traceColumnKeys(params.traceCols);
	const attributeKeys = visibleColumns.flatMap((key) =>
		key.startsWith(ATTRIBUTE_PREFIX) ? [key.slice(ATTRIBUTE_PREFIX.length)] : [],
	);
	const resetPage = useCallback(() => {
		void setParams({ page: null }, { history: "replace" });
	}, [setParams]);
	const canFollow = range.kind === "relative" && params.page.length === 0;
	const live = params.live === "1" && canFollow;
	const absolute = range.kind === "absolute";
	// An absolute range, such as the toolbar's Earlier arrow or a zoom gives, ends Live for good.
	useEffect(() => {
		if (absolute && params.live !== null) void setParams({ live: null }, { history: "replace" });
	}, [absolute, params.live, setParams]);
	// The window waits for in-flight reads, which a new window would abandon before they finish.
	const [reading, setReading] = useState(false);
	const now = useNow(live && !reading ? ARRIVAL_POLL_MS : undefined).getTime();
	const [pausedEnd, setPausedEnd] = useState(Date.now);
	const frozenEnd = Math.max(pausedEnd, refreshedAt);
	const windowEnd = live ? Math.max(now, frozenEnd) : frozenEnd;
	const bounds = resolveWindow(range, windowEnd);
	const scopeReady = scopedResourceIds === null || scopedResourceIds.length > 0;
	const runnable = canRun({ workspaceId, environmentId, installation });
	const orderBy = params.sort === null ? TraceOrder.START_TIME : TRACE_ORDERS[params.sort];
	const ascending = params.dir === "asc";
	const query = queryStr(tokens, text);
	const filters = {
		workspaceId,
		installation,
		environmentId,
		resourceIds: scopedResourceIds ?? [],
		start: bounds.from,
		end: bounds.to,
	};
	const listed = useTokenPage(
		observabilityMethod(filters, "listTraces"),
		scopedRequest(filters, {
			startTime: msToTimestamp(bounds.from),
			endTime: msToTimestamp(bounds.to),
			query,
			pageSize: params.size,
			orderBy,
			descending: !ascending,
		}),
		params.page,
		{ enabled: scopeReady && runnable, staleTime: Infinity, placeholderData: keepPreviousData },
		null,
		resetPage,
	);
	const browse = listed.query;
	const rejected = listed.error === null ? null : queryError(listed.error, query);
	const error = useHeldError(rejected === null ? listed.error : null, browse.isFetching);
	const widthSeconds = bucketSeconds(bounds.to - bounds.from);
	const overview = useTraceBuckets({
		...filters,
		query,
		intervalSeconds: widthSeconds,
		enabled: scopeReady,
	});
	const readingNow = browse.isFetching || overview.isFetching;
	if (reading !== readingNow) setReading(readingNow);
	const unfiltered = tokens.filter((t) => t.key !== "status");
	const statusFree = unfiltered.length === tokens.length;
	// The tabs count from the histogram without status tokens, which the All tab's overview has already loaded.
	const unfilteredOverview = useTraceBuckets({
		...filters,
		query: queryStr(unfiltered, text),
		intervalSeconds: widthSeconds,
		enabled: scopeReady && !statusFree,
	});
	const tabTotals = scopeReady ? (statusFree ? overview : unfilteredOverview).data?.total : undefined;
	const openId = params.trace;
	const shownId = useHeldWhileClosed(openId, openId !== "");
	const detail = useGetTrace({
		workspaceId,
		installation,
		environmentId,
		resourceIds: scopedResourceIds ?? [],
		traceId: shownId,
		enabled: openId !== "" && TRACE_ID_PATTERN.test(openId) && scopeReady,
		refetchInterval: ({ state }) =>
			state.data !== undefined && spansMayArrive(summarizeTrace(state.data), state.dataUpdatedAt)
				? ARRIVAL_POLL_MS
				: false,
	});

	const traces = scopeReady ? (browse.data?.summaries ?? []) : [];
	const wantsNames = pickerOpen || suggesting;
	const wantsColumnData = wantsNames || attributeKeys.length > 0;
	const columns = useTraceColumns({
		filters,
		traces,
		attributeKeys,
		withNames: wantsNames,
		enabled: runnable && wantsColumnData,
	});
	const attributeNames = traces.flatMap((trace) => columns.byId.get(trace.traceId)?.names ?? []);
	const queryAttributes = attributeNames.filter(keyFits);
	const columnsFailure = useHeldError(columns.read.error, retrying(columns.read));
	const columnsError = columnsFailure === null ? undefined : getErrorMessage(columnsFailure, "Could not load columns.");
	const attributeColumnsShown = attributeKeys.length > 0 && !pickerOpen;
	const traceCount = overview.data?.total?.traceCount;
	const total = scopeReady && traceCount !== undefined ? Number(traceCount) : undefined;
	const countLabel = (count: bigint | undefined) => (count === undefined ? undefined : formatCount(Number(count)));
	const errorsOnly = tokens.some((t) => sameToken(t, ERROR_TOKEN));
	const pager = tokenPager(params.page, browse.isFetching ? "" : listed.nextPageToken, (page) => {
		setPausedEnd(windowEnd);
		void setParams({ page, live: null }, { history: "replace" });
	});
	const shownPage = useShownPage(
		pager.page,
		tokenPageLabel(pager.page, params.size, traces.length, total),
		browse.isPlaceholderData,
	);
	const listLoading = browse.isLoading || listed.resetting;
	const loading = environmentLoading || listLoading || (!scopeReady && resourcesLoading);
	const detailError = useHeldError(detail.error, retrying(detail));
	const openTrace = detail.data === undefined ? undefined : summarizeTrace(detail.data);
	const open = (id: string) => {
		void setParams({ trace: id, span: null });
	};
	const onListKeyDown = useListNavigation(
		traces.map((trace) => trace.traceId),
		params.span === null ? openId || null : null,
		open,
	);
	const close = () => {
		void setParams({ trace: null, span: null });
	};
	const crossesDay = formatIsoDate(bounds.from, timePref) !== formatIsoDate(bounds.to, timePref);
	const valueCounts = (key: FieldKey): [string, number][] => {
		if (key === "resource") return resources.map((r) => [r.slug, 0]);
		if (key === "component") return [...new Set(traces.map((t) => t.serviceName))].map((name) => [name, 0]);
		if (key === "status")
			return [
				["error", 0],
				["ok", 0],
			];
		if (key === "trace") return traces.map((t) => [t.traceId, Number(t.spanCount)]);
		if (key === "duration")
			return [
				[">100", 0],
				[">500", 0],
				[">1000", 0],
			];
		if (key === "spans")
			return [
				[">5", 0],
				[">20", 0],
				[">50", 0],
			];
		return [];
	};

	const zoom = (from: number, to: number) => {
		setZoomPrev(zoomPrev ?? range);
		void setParams({
			...windowValues({ kind: "absolute", from, to }),
			page: null,
		});
	};
	const resetZoom = () => {
		if (zoomPrev === null) return;
		setZoomPrev(null);
		void setParams({ ...windowValues(zoomPrev), page: null });
	};
	const sorting = [{ id: params.sort === "operation" ? "span" : (params.sort ?? START_TIME), desc: !ascending }];
	const onSorting = (next: { id: string; desc: boolean }) => {
		const id = next.id === "span" ? "operation" : next.id;
		void setParams({
			sort: SORT_IDS.find((sortId) => sortId === id) ?? null,
			dir: next.desc ? null : "asc",
			page: null,
		});
	};

	const header = (
		<ViewHeader
			live={{
				on: live,
				title: live ? "Pause trace updates" : "Refresh traces as they arrive",
				onToggle: () => {
					if (live) {
						setPausedEnd(windowEnd);
						void setParams({ live: null }, { history: "replace" });
						return;
					}
					setPausedEnd(Date.now());
					if (range.kind === "absolute") setRange({ kind: "relative", spanMs: range.to - range.from });
					void setParams({ live: "1", page: null }, { history: "replace" });
				},
			}}
		/>
	);

	if (error !== null && isUnimplemented(error)) {
		return (
			<>
				{header}
				<ObsHero
					view="traces"
					title="Traces unavailable"
					body={
						installation
							? "This installation has no trace store connected. Loco's own traces show up here once it does."
							: "This installation has no trace store connected. Traces your services send over OTLP show up here once it does."
					}
				/>
			</>
		);
	}
	if (error !== null && rejected === null) {
		return (
			<>
				{header}
				<QueryBar valueCounts={valueCounts} attributes={queryAttributes} onOpenChange={setSuggesting} />
				<ErrorState error={error} what="traces" rpc={listTraces} onRetry={browse.refetch} />
			</>
		);
	}
	// An unfiltered first page with no rows means the range holds no traces at all.
	const unfilteredFirstPage = pager.page === 0 && query === "";
	if (unfilteredFirstPage && browse.data?.summaries.length === 0) {
		return (
			<>
				{header}
				<ObsHero view="traces" title="No traces collected" action={<WidenRangeButton />}>
					{!installation && <TraceSetup />}
				</ObsHero>
			</>
		);
	}

	return (
		<>
			{header}
			<QueryBar valueCounts={valueCounts} attributes={queryAttributes} onOpenChange={setSuggesting} />
			{rejected !== null && <QueryErrorLine error={rejected} />}
			<Section
				title="Overview"
				card={false}
				actions={
					zoomPrev !== null && (
						<Button variant="ghost" size="sm" onClick={resetZoom}>
							<ZoomOutIcon />
							Reset zoom
						</Button>
					)
				}
			>
				<TraceOverview
					data={scopeReady ? overview.data : undefined}
					loading={scopeReady && overview.isLoading}
					error={rejected === null ? overview.error : null}
					onRetry={overview.refetch}
					widthSeconds={widthSeconds}
					from={bounds.from}
					to={bounds.to}
					onZoom={zoom}
				/>
			</Section>
			<section aria-label="Trace list" className="flex min-w-0 flex-col rounded-card bg-panel">
				<div className="flex flex-wrap items-center gap-2 px-5 pt-3 pb-1.5">
					<ToggleGroup
						variant="segmented"
						aria-label="Show"
						value={[errorsOnly ? "errors" : "all"]}
						onValueChange={(v: string[]) => {
							setQuery(v[0] === "errors" ? [...unfiltered, ERROR_TOKEN] : unfiltered, text);
						}}
					>
						<ToggleGroupItem value="all" count={countLabel(tabTotals?.traceCount)}>
							All
						</ToggleGroupItem>
						<ToggleGroupItem value="errors" count={countLabel(tabTotals?.errorCount)}>
							Errors
						</ToggleGroupItem>
					</ToggleGroup>
				</div>
				{columnsFailure !== null && attributeColumnsShown && (
					<div className="px-5 pb-2">
						<PartialError
							title="Couldn’t load the column values"
							detail={getErrorMessage(columnsFailure)}
							error={columnsFailure}
							onRetry={columns.read.refetch}
						/>
					</div>
				)}
				<TraceList
					columns={visibleColumns}
					onColumns={(traceCols) => {
						void setParams({ traceCols }, { history: "replace" });
					}}
					columnsLoading={pickerOpen && columns.read.isFetching && attributeNames.length === 0}
					columnsError={columnsError}
					attributeNames={attributeNames}
					columnValues={columns.byId}
					pendingIds={columns.pending}
					onPickerOpen={setPickerOpen}
					traces={traces}
					loading={loading}
					openId={openId}
					crossesDay={crossesDay}
					today={formatIsoDate(windowEnd, timePref)}
					resourceName={(t) => traceIdentity(t, resourceById.get(t.resourceId)?.slug)}
					resourceHeader={installation ? "Component" : "Resource"}
					onOpen={open}
					sorting={sorting}
					onSorting={onSorting}
					widths={params.widths}
					onWidths={(next) => {
						void setParams({ widths: next }, { history: "replace" });
					}}
					empty={rejected === null ? <NoMatches title="No requests match." /> : null}
				/>
				<Pager
					label={shownPage.label}
					page={shownPage.page}
					loading={loading}
					total={traces.length}
					pageSizes={PAGE_SIZES}
					pageSize={params.size}
					onPageSize={(size) => {
						void setParams({ page: null, size }, { history: "replace" });
					}}
					onFirst={browse.isFetching ? null : pager.onFirst}
					onPrev={browse.isFetching ? null : pager.onPrev}
					onNext={browse.isFetching ? null : pager.onNext}
				/>
			</section>
			<TraceDrawer
				onKeyDown={onListKeyDown}
				open={openId !== ""}
				traceId={shownId}
				trace={openTrace}
				links={detail.data}
				arriving={spansMayArrive(openTrace, detail.dataUpdatedAt)}
				loading={detail.isLoading && detailError === null}
				error={detailError}
				onRetry={async () => await detail.refetch()}
				onClose={close}
			/>
		</>
	);
}

function TraceTime({ trace, crossesDay, today }: { trace: TraceSummary; crossesDay: boolean; today: string }) {
	const timePref = useTimePreferences();
	const startMs = timestampMs(trace.startTime);
	return (
		<span className="truncate font-mono whitespace-nowrap text-fg3">
			{crossesDay || formatIsoDate(startMs, timePref) !== today
				? formatDateTime(startMs, true, false, timePref)
				: formatClock(startMs, false, timePref)}
		</span>
	);
}

function traceColumns({
	onOpen,
	crossesDay,
	today,
	resourceName,
	resourceHeader,
}: {
	crossesDay: boolean;
	today: string;
	resourceName: (t: TraceSummary) => ReturnType<typeof traceIdentity>;
	resourceHeader: string;
	onOpen: (id: string) => void;
}): DataColumn<TraceSummary>[] {
	return [
		{
			id: START_TIME,
			accessorFn: (t) => timestampMs(t.startTime),
			header: "Time",
			size: 150,
			sortDescFirst: true,
			cell: ({ row }) => <TraceTime trace={row.original} crossesDay={crossesDay} today={today} />,
		},
		{
			id: "status",
			accessorFn: (t) => t.status,
			header: "Status",
			size: 80,
			sortDescFirst: true,
			cell: ({ row }) => {
				const failed = row.original.status === TraceStatus.ERROR;
				return <StatusBadge glyph={failed ? "err" : "ok"} label={failed ? "Error" : "OK"} />;
			},
		},
		{
			id: "resource",
			accessorFn: (t) => t.resourceId,
			header: resourceHeader,
			size: 210,
			minSize: 100,
			maxSize: 640,
			sortDescFirst: true,
			cell: ({ row }) => {
				const { name, service } = resourceName(row.original);
				const components = row.original.platformComponents;
				const ownService = service !== undefined && !components.includes(service) ? service : undefined;
				return (
					<span className="flex min-w-0 items-center gap-1.5">
						{components.map((component) => (
							<span
								key={component}
								className="inline-flex shrink-0 items-center gap-1 rounded-sm border border-line2 px-1.5 py-0.5 text-[11px] text-fg2"
							>
								<GlobeIcon aria-hidden className="size-3" />
								{component === "loco-gateway" ? "Loco gateway" : component}
							</span>
						))}
						{components.length > 0 && <ArrowRightIcon aria-label="to" className="size-3 shrink-0 text-fg3" />}
						<CellText text={name} className="min-w-0 text-[12.5px]" />
						{ownService !== undefined && (
							<span className="min-w-0 shrink-[3] truncate text-[11.5px] text-fg3">{ownService}</span>
						)}
					</span>
				);
			},
		},
		{
			id: "span",
			accessorFn: (t) => t.rootSpanName,
			header: "Root span",
			size: 260,
			sortDescFirst: true,
			meta: { grow: true, primary: true },
			cell: ({ row }) => <TraceOperation trace={row.original} onOpen={onOpen} />,
		},
		{
			id: "duration",
			accessorFn: (t) => Number(t.durationNanos),
			header: "Duration",
			size: 100,
			sortDescFirst: true,
			meta: { align: "end" },
			cell: ({ row }) => (
				<span
					className={cn("font-mono", row.original.status === TraceStatus.ERROR ? "text-bad-fg" : "text-foreground")}
				>
					{durationLabel(row.original.durationNanos)}
				</span>
			),
		},
		{
			id: "spans",
			accessorFn: (t) => Number(t.spanCount),
			header: "Spans",
			size: 70,
			sortDescFirst: true,
			meta: { align: "end" },
			cell: ({ row }) => <span className="font-mono text-fg3">{String(row.original.spanCount)}</span>,
		},
	];
}

// ListTracesParams.attribute_keys in observability.proto bounds these.
const MAX_ATTRIBUTE_COLUMNS = 32;
const MAX_ATTRIBUTE_KEY_BYTES = 256;
const FULL_MESSAGE = `A table shows at most ${String(MAX_ATTRIBUTE_COLUMNS)} attribute columns.`;

function keyFits(key: string): boolean {
	return key !== "" && new TextEncoder().encode(key).length <= MAX_ATTRIBUTE_KEY_BYTES;
}

/** The URL's trace columns, once each, without keys the API would reject. */
function traceColumnKeys(keys: string[]): string[] {
	let attributes = 0;
	return [...new Set(keys)].filter((key) => {
		if (!key.startsWith(ATTRIBUTE_PREFIX)) return STANDARD_COLUMNS.includes(key);
		if (!keyFits(key.slice(ATTRIBUTE_PREFIX.length)) || attributes === MAX_ATTRIBUTE_COLUMNS) return false;
		attributes++;
		return true;
	});
}

interface ColumnValues {
	/** The attribute_keys the values were read for, joined by newlines. */
	keys: string;
	attributes: Record<string, string>;
	/** The root span's attribute names, or null when they were not read. */
	names: string[] | null;
}

const NO_COLUMN_VALUES = new Map<string, ColumnValues>();

// Values of traces that left the list stay until this many are kept, oldest dropped first.
const MAX_STORED_TRACES = 1000;

/**
 * Root attribute values of the listed traces, from a second ListTraces read of their IDs and the time
 * they cover. Each trace is read once per set of keys, so a Live refresh reads only traces new to the
 * list; names are read only while withNames is set. Values read for earlier keys stay until new ones
 * arrive.
 */
function useTraceColumns({
	filters,
	traces,
	attributeKeys,
	withNames,
	enabled,
}: {
	filters: Parameters<typeof scopedRequest>[0];
	traces: TraceSummary[];
	attributeKeys: string[];
	withNames: boolean;
	enabled: boolean;
}) {
	const keys = attributeKeys.join("\n");
	// A trace's root differs between scopes, so values read in another scope are dropped.
	const scope = JSON.stringify([filters.installation, filters.workspaceId, filters.environmentId, filters.resourceIds]);
	const [stored, setStored] = useState(() => ({ scope, byId: NO_COLUMN_VALUES }));
	const byId = stored.scope === scope ? stored.byId : NO_COLUMN_VALUES;
	const missing = traces.filter((trace) => needsRead(byId.get(trace.traceId), keys, withNames));
	const covered = tracesWindow(missing);
	const read = useQuery(
		observabilityMethod(filters, "listTraces"),
		scopedRequest(filters, {
			startTime: msToTimestamp(covered.from),
			endTime: msToTimestamp(covered.to),
			pageSize: missing.length,
			traceIds: missing.map((trace) => trace.traceId).toSorted(),
			attributeKeys,
			includeAttributeKeys: withNames,
		}),
		{ enabled: enabled && missing.length > 0, staleTime: Infinity },
	);
	// Each response merges into byId once, while rendering, so the next render reads only what is missing.
	const received = read.data;
	const [merged, setMerged] = useState(received);
	if (received !== undefined && received !== merged) {
		setMerged(received);
		const next = new Map(byId);
		for (const trace of received.summaries) {
			const names = withNames ? trace.availableAttributeKeys : (byId.get(trace.traceId)?.names ?? null);
			next.delete(trace.traceId);
			next.set(trace.traceId, { keys, attributes: trace.attributes, names });
		}
		for (const id of next.keys()) {
			if (next.size <= MAX_STORED_TRACES) break;
			next.delete(id);
		}
		setStored({ scope, byId: next });
	}
	const pending = new Set(read.isFetching ? missing.map((trace) => trace.traceId) : []);
	return { byId, pending, read };
}

/** Whether a trace has no values for keys yet, or no names while they are wanted. */
function needsRead(values: ColumnValues | undefined, keys: string, withNames: boolean): boolean {
	if (values?.keys !== keys) return true;
	return withNames && values.names === null;
}

/** The time the traces cover, from the first start to the last end. */
function tracesWindow(traces: TraceSummary[]): { from: number; to: number } {
	if (traces.length === 0) return { from: 0, to: 0 };
	const starts = traces.map((trace) => timestampMs(trace.startTime));
	const ends = traces.map((trace, i) => starts[i]! + Math.ceil(Number(trace.durationNanos) / 1e6));
	return { from: Math.min(...starts), to: Math.max(...ends) + 1 };
}

/** A root span attribute column; a trace whose value is still loading shows an empty cell. */
function attributeColumn(
	id: string,
	header: string,
	values: Map<string, ColumnValues>,
	pendingIds: Set<string>,
): DataColumn<TraceSummary> {
	const key = id.slice(ATTRIBUTE_PREFIX.length);
	return {
		id,
		header,
		size: 190,
		meta: { fit: true, fitMax: 190 },
		enableSorting: false,
		cell: ({ row }) => {
			const attributes = values.get(row.original.traceId)?.attributes ?? {};
			if (Object.hasOwn(attributes, key)) return <CellText text={attributes[key]!} className="font-mono" />;
			return pendingIds.has(row.original.traceId) ? null : <CellText text="—" className="font-mono" />;
		},
	};
}

function TraceList({
	columns: shown,
	onColumns,
	columnsLoading,
	columnsError,
	attributeNames,
	columnValues,
	pendingIds,
	onPickerOpen,
	traces,
	loading,
	openId,
	crossesDay,
	today,
	resourceName,
	resourceHeader,
	onOpen,
	sorting,
	onSorting,
	widths,
	onWidths,
	empty,
}: {
	columns: string[];
	onColumns: (next: string[]) => void;
	columnsLoading: boolean;
	columnsError: string | undefined;
	attributeNames: string[];
	columnValues: Map<string, ColumnValues>;
	pendingIds: Set<string>;
	onPickerOpen: (open: boolean) => void;
	traces: TraceSummary[];
	loading: boolean;
	openId: string;
	crossesDay: boolean;
	today: string;
	resourceName: (t: TraceSummary) => ReturnType<typeof traceIdentity>;
	resourceHeader: string;
	onOpen: (id: string) => void;
	sorting: { id: string; desc: boolean }[];
	onSorting: (next: { id: string; desc: boolean }) => void;
	widths: ColumnWidths;
	onWidths: (next: ColumnWidths) => void;
	empty: ReactNode;
}) {
	const standard = traceColumns({ crossesDay, today, resourceName, resourceHeader, onOpen });
	const added = shown.filter((key) => key.startsWith(ATTRIBUTE_PREFIX));
	const full = added.length >= MAX_ATTRIBUTE_COLUMNS;
	const found = attributeNames.filter(keyFits);
	const attributes = [...new Set([...added, ...found.map((key) => ATTRIBUTE_PREFIX + key)])].toSorted();
	const attributeLabel = (key: string) =>
		standard.some((column) => String(column.header).toLowerCase() === key.toLowerCase()) ? `${key} (attribute)` : key;
	const columns = [
		...standard.filter((column) => column.id === "span" || shown.includes(column.id)),
		...added.map((id) =>
			attributeColumn(id, attributeLabel(id.slice(ATTRIBUTE_PREFIX.length)), columnValues, pendingIds),
		),
	];
	const table = useDataTable("traces", {
		columnPicker: {
			columns: shown,
			onColumns,
			loading: columnsLoading,
			error: columnsError ?? (full ? FULL_MESSAGE : undefined),
			onOpenChange: onPickerOpen,
			options: [
				...standard
					.filter((column) => column.id !== "span")
					.map((column) => ({ key: column.id, label: String(column.header), group: "Columns" })),
				...attributes.map((id) => {
					const key = id.slice(ATTRIBUTE_PREFIX.length);
					return {
						key: id,
						label: attributeLabel(key),
						attributeKey: key,
						group: attributeGroup(key),
						mono: true,
						disabled: full && !added.includes(id),
					};
				}),
			],
			validateColumn: (key) => {
				if (!keyFits(key)) return `Attribute keys can be at most ${String(MAX_ATTRIBUTE_KEY_BYTES)} bytes.`;
				if (full) return FULL_MESSAGE;
				return null;
			},
			onAddColumn: (key) => {
				const id = ATTRIBUTE_PREFIX + key;
				if (!shown.includes(id)) onColumns([...shown, id]);
			},
		},
		columns: columns.map((column) => ({ ...column, enableHiding: false })),
		data: traces,
		getRowId: (t) => t.traceId,
		manualSorting: true,
		state: { sorting, columnSizing: widths },
		onColumnSizingChange: (updater) => {
			onWidths(functionalUpdate(updater, widths));
		},
		onSortingChange: (updater) => {
			const next = functionalUpdate(updater, sorting)[0];
			if (next !== undefined) onSorting(next);
		},
	});
	return (
		<DataTable
			table={table}
			label="Traces"

			className="text-[12px] [--row-h:34px] [&_td]:py-1"
			loading={loading}

			empty={empty}
			activeRowId={openId}
			rowClassName={(row) =>
				row.original.status === TraceStatus.ERROR && "[&_td]:text-bad-fg [&_td_:not([data-status-badge])]:text-bad-fg"
			}
			onRowClick={(row) => {
				onOpen(row.id);
			}}
			rowLabel={(row) => `Open trace ${row.original.rootSpanName || row.original.traceId}`}
		/>
	);
}

function TraceOperation({ trace, onOpen }: { trace: TraceSummary; onOpen: (id: string) => void }) {
	const { rootSpanName, httpPath, httpPathSource } = trace;
	const name = rootSpanName || "Unnamed span";
	const expanded = httpPath !== "" && !rootSpanName.includes(httpPath);
	const label = expanded ? `${name} ${httpPath}` : name;
	const annotated = expanded && httpPathSource !== "";
	return (
		<div className="flex min-w-0 items-center gap-2">
			{annotated ? (
				<Tooltip>
					<TooltipTrigger
						render={
							<button
								type="button"
								onClick={() => {
									onOpen(trace.traceId);
								}}
							/>
						}
						className="min-w-0 truncate border-b border-dashed border-fg4 font-mono text-foreground"
					>
						{label}
					</TooltipTrigger>
					<TooltipContent role="tooltip">
						Path from {httpPathSource}. The span is called {name}.
					</TooltipContent>
				</Tooltip>
			) : (
				<CellText text={label} className="font-mono text-foreground" />
			)}
		</div>
	);
}
