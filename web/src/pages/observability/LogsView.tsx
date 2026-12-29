import { useListNavigation } from "@/hooks/useListNavigation";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { TimeAxis } from "@/components/design/TimeAxis";
import { createParser, parseAsString, parseAsStringLiteral, useQueryStates } from "nuqs";
import { useEffect, useRef, useState } from "react";
import { queryLogs } from "@gen/loco/observability/v1/observability-ObservabilityService_connectquery";
import { LogBucketGroup, LogOrder } from "@gen/loco/observability/v1/observability_pb";
import { ArrowUpIcon } from "lucide-react";

import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { Button } from "@/components/design/Button";
import { ErrorState, PartialError } from "@/components/design/ErrorState";
import { Pager } from "@/components/design/Pager";
import { Sheet, SheetContent, SheetTitle } from "@/components/design/Sheet";
import { Skeleton } from "@/components/design/Skeleton";
import { useWorkspace } from "@/hooks/useWorkspace";
import { useHeldWhileClosed } from "@/hooks/useHeldWhileClosed";
import { useHeldError } from "@/hooks/useHeldError";
import { useLogBuckets } from "@/hooks/useLogBuckets";
import { useQueryLogs } from "@/hooks/useQueryLogs";
import { useTailLogs } from "@/hooks/useTailLogs";
import { isUnimplemented } from "@/lib/error-handler";
import { formatCount } from "@/lib/format";
import { pagingParsers } from "@/lib/paging";
import { createLogHistory, moveLogHistory, oldestLogHistory } from "@/lib/log-history";
import { DAY_MS, formatDateTime, msToTimestamp } from "@/lib/time";
import { DEFAULT_SPAN_MS, msParser, windowLabel, windowSpan } from "@/lib/obs-time";
import { cn } from "@/lib/utils";

import { type ColumnKey, SYSTEM_COLUMNS, columnsParser, widthsParser } from "./columns";
import { useObs, useObsNow } from "./context";
import { LEVEL_LABEL } from "./format";
import { LogDetail } from "./LogDetail";
import { type LogPlayback, cancelLogResume, completeLogResume, logPlaybackForKey } from "./log-playback";
import { LogTable } from "./LogTable";
import { ObsHero, WidenRangeButton, coversWholeRange } from "./ObsEmpty";
import {
	type FieldKey,
	LEVELS,
	type Level,
	buildBackendQuery,
	chosenValues,
	parseQuery,
	queryError,
	queryStr,
	searchWords,
	withChoice,
} from "./query";
import { QueryBar, QueryErrorLine } from "./QueryBar";
import { logVolume } from "./log-volume";
import { CLUSTER_ATTRIBUTE, type LogRow, logAttributeKeys, toRows, visibleLogRows } from "./rows";
import { PAGE_SIZES, VOLUME_BARS_HEIGHT, VolumeBars, type VolumeBucket } from "./shared";
import { ViewHeader } from "./ViewHeader";
import { InlineCode } from "@/components/design/InlineCode";

const BATCH = 1000;
const BUCKETS = 60;
const DEFAULT_PAGE_SIZE = 50;
const LOG_PAGE_SIZES = [...PAGE_SIZES, 250];
const LAST_PAGE = "last";
const { page: pageParser, size: sizeParser } = pagingParsers(LOG_PAGE_SIZES, DEFAULT_PAGE_SIZE);
const LOGS_PARAMS = {
	page: createParser<number | typeof LAST_PAGE>({
		parse: (raw) => (raw === LAST_PAGE ? LAST_PAGE : pageParser.parse(raw)),
		serialize: (page) => (page === LAST_PAGE ? LAST_PAGE : pageParser.serialize(page)),
	}).withDefault(0),
	size: sizeParser,
	log: parseAsString,
	cols: columnsParser,
	widths: widthsParser,
	at: msParser,
	live: parseAsStringLiteral(["0"]),
};
const SYSTEM_LOGS_PARAMS = { ...LOGS_PARAMS, cols: columnsParser.withDefault(SYSTEM_COLUMNS) };
const SAMPLED_KEYS: ReadonlySet<FieldKey> = new Set([
	"component",
	"cluster",
	"region",
	"replica",
	"build",
	"method",
	"trace",
]);
const TAIL_TICK_MS = 1000;
const IDLE_TICK_MS = 15_000;
const FRESH_MS = 1800;

const LEVEL_COLOR: Record<Level, string> = {
	error: "var(--err)",
	warn: "var(--lv-warn)",
	info: "var(--series-2)",
	debug: "var(--lv-debug)",
};

function nearest(rows: LogRow[], ts: number): LogRow | undefined {
	let best: LogRow | undefined;
	for (const r of rows) {
		if (best === undefined || Math.abs(r.ts - ts) < Math.abs(best.ts - ts)) best = r;
	}
	return best;
}

export function LogsView() {
	const timePref = useTimePreferences();
	const {
		orgId,
		workspaceId,
		installation,
		environmentId,
		environmentLoading,
		resources,
		scopedResourceIds,
		resourceById,
		maxMs,
		range,
		setRange,
		tokens,
		text,
		setQuery,
		refreshedAt,
	} = useObs();
	const [params, setParams] = useQueryStates(installation ? SYSTEM_LOGS_PARAMS : LOGS_PARAMS, { history: "replace" });
	const { workspace } = useWorkspace(orgId, workspaceId);
	const { size, page, log: selectedKey, cols: columns, widths, at: anchor, live } = params;
	const [history, setHistory] = useState(createLogHistory);
	const [hasHadLogs, setHasHadLogs] = useState(false);
	const [focusActive, setFocusActive] = useState(anchor !== null);
	const [windowEnd, setWindowEnd] = useState(Date.now);
	const [freezeTs, setFreezeTs] = useState<number | null>(null);
	// Per-resource counts only feed the suggestion list, so they load while it is open.
	const [suggesting, setSuggesting] = useState(false);
	const backend = buildBackendQuery(tokens, text, scopedResourceIds);
	const spanMs = windowSpan(range);
	const queryKey = JSON.stringify([
		workspaceId,
		installation,
		environmentId,
		backend.query,
		backend.resourceIds,
		backend.impossible,
		range,
		anchor,
		refreshedAt,
	]);
	const [prevKey, setPrevKey] = useState(queryKey);
	const cursor = history.current.cursor;
	const playbackKey = JSON.stringify([queryKey, cursor, history.current.order]);
	const [playback, setPlayback] = useState<LogPlayback>({
		key: playbackKey,
		on: live === null,
		pending: null,
		paused: null,
	});
	useEffect(() => {
		const cancel = () => {
			setPlayback(cancelLogResume);
		};
		window.addEventListener("popstate", cancel);
		return () => {
			window.removeEventListener("popstate", cancel);
		};
	}, []);
	const currentPlayback = logPlaybackForKey(playback, playbackKey);
	if (currentPlayback !== playback) setPlayback(currentPlayback);
	const canTail = anchor === null && range.kind === "relative";
	const tail = playback.on && canTail;
	const nowMs = useObsNow(tail ? TAIL_TICK_MS : IDLE_TICK_MS);
	if (prevKey !== queryKey) {
		setPrevKey(queryKey);
		setHasHadLogs(false);
		setHistory(createLogHistory());
		setWindowEnd(Math.max(windowEnd, nowMs));
		setFocusActive(anchor !== null);
		if (!canTail) setPlayback({ ...currentPlayback, pending: null, paused: null });
	}
	const historyFrom =
		range.kind === "absolute" ? range.from : anchor === null ? windowEnd - spanMs : anchor - spanMs / 2;
	const historyTo =
		range.kind === "absolute" ? range.to : anchor === null ? windowEnd : Math.min(windowEnd, anchor + spanMs / 2);

	const logs = useQueryLogs({
		workspaceId,
		installation,
		environmentId,
		allEnvironments: backend.allEnvironments,
		resourceIds: backend.resourceIds,
		spanMs,
		query: backend.query,
		cursor,
		order: history.current.order,
		startTime: msToTimestamp(historyFrom),
		endTime: msToTimestamp(historyTo),
		around: anchor ?? undefined,
		limit: BATCH,
		enabled: !backend.impossible,
		keepPrevious: true,
	});
	const tailState = useTailLogs({
		workspaceId,
		installation,
		environmentId,
		allEnvironments: backend.allEnvironments,
		resourceIds: backend.resourceIds,
		query: backend.query,
		enabled: tail && cursor === "" && !backend.impossible,
	});

	const cutoffCursor = (playback.paused?.olderCursor ?? logs.olderCursor) || null;
	const newerCursor = (playback.paused?.newerCursor ?? logs.newerCursor) || null;
	const batchRows = toRows(logs.entries, resourceById, installation).toSorted((a, b) => b.ts - a.ts);
	const allTail = tail && cursor === "" ? toRows(tailState.entries, resourceById, installation) : [];

	const frozen = selectedKey !== null && freezeTs !== null;
	const tailRows = frozen ? allTail.filter((r) => r.ts <= freezeTs) : allTail;
	const held = frozen ? allTail.length - tailRows.length : 0;
	const rows = visibleLogRows(batchRows, tailRows, playback.paused?.rows ?? null);
	const currentScopeHasLogs = rows.length > 0 && !logs.isPlaceholderData;
	if (currentScopeHasLogs && !hasHadLogs) setHasHadLogs(true);
	// The page and selected line live in the URL so a reload or shared link reopens them.
	const setView = (nextPage: number | "last", key: string | null) => {
		void setParams({ page: nextPage, log: key });
	};
	const pauseLive = () => {
		setPlayback({ ...playback, on: false, pending: null, paused: null });
		void setParams({ live: "0" });
	};
	const handleToggleTail = () => {
		setFreezeTs(null);
		if (!canTail) {
			setRange({ kind: "relative", spanMs: DEFAULT_SPAN_MS });
			void setParams({ live: null });
			setPlayback({ ...currentPlayback, on: true, pending: null, paused: null });
			return;
		}
		if (tail) {
			void setParams({ page: 0, log: selectedKey, live: "0" });
			setPlayback({
				...playback,
				on: false,
				paused: {
					rows: visibleLogRows(batchRows, allTail),
					olderCursor: logs.olderCursor,
					newerCursor: logs.newerCursor,
				},
			});
			return;
		}
		const latest = logs.refetchLatest();
		const latestKey = JSON.stringify([
			workspaceId,
			installation,
			environmentId,
			backend.query,
			backend.resourceIds,
			backend.impossible,
			range,
			null,
			refreshedAt,
		]);
		const pending = { from: playbackKey, to: JSON.stringify([latestKey, "", LogOrder.NEWEST_FIRST]) };
		setHistory(createLogHistory());
		setWindowEnd(latest.end);
		setView(0, null);
		setPlayback({ ...playback, pending });
		void latest.result.then(
			() => {
				setPlayback((current) => completeLogResume(current, pending, true));
				void setParams({ live: null });
			},
			() => {
				setPlayback((current) => completeLogResume(current, pending, false));
			},
		);
	};

	const isLoading = (logs.isLoading || environmentLoading) && !backend.impossible;
	const truncated =
		cutoffCursor !== null || newerCursor !== null || history.older.length > 0 || history.newer.length > 0;
	const from = tail ? nowMs - spanMs : historyFrom;
	const to = tail ? nowMs : historyTo;

	const volumeEnd = tail ? Math.floor(to / IDLE_TICK_MS) * IDLE_TICK_MS : to;
	const volumeStart = tail ? volumeEnd - spanMs : from;
	const intervalSeconds = Math.max(1, Math.ceil((volumeEnd - volumeStart) / 1000 / (BUCKETS - 1)));
	const volume = useLogBuckets({
		workspaceId,
		installation,
		environmentId,
		allEnvironments: backend.allEnvironments,
		resourceIds: backend.resourceIds,
		query: backend.query,
		start: volumeStart,
		end: volumeEnd,
		intervalSeconds,
		enabled: !backend.impossible,
	});
	const volumeError = useHeldError(volume.error, volume.isFetching);
	// Only workspaces have resources to count, and only while the suggestion list is open.
	const sampleResourceCounts = suggesting && !installation && !backend.impossible;
	const resourceVolume = useLogBuckets({
		workspaceId,
		installation,
		environmentId,
		allEnvironments: backend.allEnvironments,
		resourceIds: backend.resourceIds,
		query: backend.query,
		start: volumeStart,
		end: volumeEnd,
		intervalSeconds: Math.max(1, Math.ceil((volumeEnd - volumeStart) / 1000)),
		groupBy: LogBucketGroup.RESOURCE,
		enabled: sampleResourceCounts,
	});
	const bw = intervalSeconds * 1000;
	const { points, totals } = logVolume(volume.data?.buckets ?? [], volumeStart, volumeEnd, bw);
	const inRange = [...totals.values()].reduce((a, n) => a + n, 0);
	const chartStart = points[0]?.start ?? volumeStart;
	const chartEnd = chartStart + points.length * bw;
	const buckets: VolumeBucket[] = points.map((point) => {
		const total = [...point.counts.values()].reduce((a, n) => a + n, 0);
		return {
			label: `${formatDateTime(point.start, true, false, timePref)}, ${formatCount(total)} ${total === 1 ? "line" : "lines"}`,
			segments: LEVELS.map((level) => ({ value: point.counts.get(level) ?? 0, color: LEVEL_COLOR[level] })),
		};
	});

	const pages = Math.max(1, Math.ceil(rows.length / size));
	const focused = selectedKey === null && focusActive && anchor !== null ? nearest(rows, anchor) : undefined;
	const effectiveKey = selectedKey ?? focused?.key ?? null;
	const selIdx = effectiveKey !== null ? rows.findIndex((r) => r.key === effectiveKey) : -1;
	const selRow = selIdx >= 0 ? rows[selIdx] : undefined;
	const curPage =
		focused !== undefined && selIdx >= 0
			? Math.floor(selIdx / size)
			: page === "last"
				? pages - 1
				: Math.min(page, pages - 1);
	const pageRows = rows.slice(curPage * size, curPage * size + size);
	const attributes = logAttributeKeys(pageRows);
	const canOlder = curPage < pages - 1 || history.older.length > 0 || cutoffCursor !== null;
	const canNewer = curPage > 0 || history.newer.length > 0 || newerCursor !== null;

	const select = (key: string | null) => {
		setFocusActive(false);
		if (key === null) {
			setFreezeTs(null);
			setView(curPage, null);
			return;
		}
		const idx = rows.findIndex((r) => r.key === key);
		setView(idx >= 0 ? Math.floor(idx / size) : curPage, key);
		if (freezeTs === null || selectedKey === null) setFreezeTs(rows[0]?.ts ?? nowMs);
	};
	const onListKeyDown = useListNavigation(
		pageRows.map((row) => row.key),
		selRow?.key ?? null,
		select,
	);
	const drawerRef = useRef<HTMLDivElement>(null);
	const shownKey = useHeldWhileClosed(selRow?.key ?? null, selRow !== undefined);
	const shownRow = shownKey === null ? undefined : rows.find((r) => r.key === shownKey);
	const toOlderBatch = () => {
		pauseLive();
		setHistory(moveLogHistory(history, "older", cutoffCursor ?? ""));
		setView(0, null);
	};
	const toNewerBatch = () => {
		pauseLive();
		setHistory(moveLogHistory(history, "newer", newerCursor ?? ""));
		setView("last", null);
	};
	const atNewest = curPage === 0 && history.newer.length === 0 && newerCursor === null;
	const atOldest = curPage === pages - 1 && history.older.length === 0 && cutoffCursor === null;

	const valueCounts = (key: FieldKey): [string, number][] => {
		const m = new Map<string, number>();
		const add = (v: string, c = 1) => {
			if (v !== "") m.set(v, (m.get(v) ?? 0) + c);
		};
		if (key === "level")
			LEVELS.forEach((l) => {
				add(l, totals.get(l) ?? 0);
			});
		if (key === "resource") {
			resources.forEach((r) => {
				add(r.slug, 0);
			});
			for (const b of resourceVolume.data?.buckets ?? []) {
				const name = resourceById.get(b.resourceId)?.slug;
				if (name !== undefined) add(name, Number(b.count));
			}
		}
		if (key === "level" || key === "resource") return [...m.entries()].toSorted((a, b) => b[1] - a[1]);
		for (const r of rows) {
			if (key === "component") add(r.resourceName);
			if (key === "cluster") add(r.entry.resourceAttributes[CLUSTER_ATTRIBUTE] ?? "");
			if (key === "region") add(r.region);
			if (key === "replica") add(r.replica);
			if (key === "build") add(r.build);
			if (key === "method") add(r.entry.logAttributes["method"] ?? "");
			if (key === "trace") add(r.entry.traceId);
		}
		return [...m.entries()].toSorted((a, b) => b[1] - a[1]);
	};

	const freeWords = searchWords(text);
	const tailError = tail ? tailState.error : null;
	const error = logs.error ?? tailError;
	// The failed read is the lines' query when it failed, otherwise the live tail.
	const retryFailedRead = logs.error === null ? tailState.retry : logs.refetch;
	const query = queryStr(tokens, text);
	const setColumns = (next: ColumnKey[]) => {
		void setParams({ cols: next });
	};
	const pressedLevels = LEVELS.filter((l) => chosenValues(query, "level").some((value) => value.toLowerCase() === l));
	const toggleLevel = (level: Level) => {
		const next = LEVELS.filter((l) => pressedLevels.includes(l) !== (l === level));
		const changed = parseQuery(withChoice(query, "level", next));
		setQuery(changed.tokens, changed.text);
	};
	const away = anchor !== null || range.kind === "absolute";

	const returnToLatest = () => {
		setRange({ kind: "relative", spanMs });
	};
	const header = (
		<ViewHeader
			live={{
				on: tail,
				pending: playback.pending !== null,
				disabled: (canTail && cursor !== "") || backend.impossible,
				title: tail ? "Pause live tail" : "Stream new logs as they arrive",
				onToggle: handleToggleTail,
			}}
			refreshDisabled={backend.impossible || playback.pending !== null}
			actions={
				away && (
					<Button variant="ghost" onClick={returnToLatest}>
						Return to latest
					</Button>
				)
			}
		/>
	);

	if (!isLoading && error !== null && isUnimplemented(error)) {
		return (
			<>
				{header}
				<ObsHero
					view="logs"
					title="Logs aren't available here yet"
					body={
						installation ? (
							"This installation has no log store connected. Loco's own logs show up here once it does."
						) : (
							<>
								This installation has no log store connected. Anything your resources print to{" "}
								<InlineCode>stdout</InlineCode> or <InlineCode>stderr</InlineCode> shows up here once it does.
							</>
						)
					}
				/>
			</>
		);
	}

	const rejected = error === null ? null : queryError(error, backend.query);
	if (rejected !== null) {
		return (
			<>
				{header}
				<QueryBar
					valueCounts={valueCounts}
					sampledKeys={SAMPLED_KEYS}
					attributes={attributes}
					onOpenChange={setSuggesting}
				/>
				<QueryErrorLine error={rejected} />
			</>
		);
	}

	if (!isLoading && logs.error !== null) {
		return (
			<>
				{header}
				<QueryBar
					valueCounts={valueCounts}
					sampledKeys={SAMPLED_KEYS}
					attributes={attributes}
					onOpenChange={setSuggesting}
				/>
				<ErrorState error={logs.error} what="logs" rpc={queryLogs} onRetry={logs.refetch} />
			</>
		);
	}

	const seenLogs = rows.length > 0 || hasHadLogs;
	const volumeActive = inRange > 0 || volume.isFetching;
	const settledUnfiltered = !isLoading && error === null && query === "";
	const firstRun = settledUnfiltered && !seenLogs && !volumeActive;

	return (
		<>
			{header}
			{firstRun ? (
				<ObsHero
					view="logs"
					title={
						anchor !== null
							? "No logs around this time"
							: coversWholeRange(range, maxMs)
								? "No logs collected"
								: `No logs in the ${windowLabel(range, timePref).toLowerCase()}`
					}
					body={
						installation ? (
							"Logs from platform services appear here."
						) : (
							<>
								Anything{" "}
								{workspace === undefined ? (
									"your"
								) : (
									<>
										<InlineCode>{workspace.name}</InlineCode>&apos;s
									</>
								)}{" "}
								resources write to <InlineCode>stdout</InlineCode> or <InlineCode>stderr</InlineCode> lands here.
							</>
						)
					}
					action={<WidenRangeButton />}
				/>
			) : (
				<>
					<QueryBar
						valueCounts={valueCounts}
						sampledKeys={SAMPLED_KEYS}
						attributes={attributes}
						onOpenChange={setSuggesting}
					/>
					<section aria-label="Log volume" className="flex flex-col gap-2.5 rounded-card bg-panel px-5 pt-4 pb-3.5">
						<ToggleGroup
							multiple
							aria-label="Log levels"
							data-log-levels
							className="flex flex-wrap gap-1"
							value={pressedLevels}
							onValueChange={(values) => {
								const level = LEVELS.find((l) => values.includes(l) !== pressedLevels.includes(l));
								if (level !== undefined) toggleLevel(level);
							}}
						>
							{LEVELS.map((l) => {
								const n = totals.get(l) ?? 0;
								return (
									<ToggleGroupItem
										key={l}
										value={l}
										className={cn(
											"inline-flex h-6.5 items-center gap-1.5 rounded-sm px-2 text-[12.5px] text-fg2 hover:bg-panel2 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none aria-pressed:bg-background aria-pressed:text-foreground aria-pressed:shadow-[inset_0_0_0_1px_var(--line2)]",
											n === 0 && "opacity-55 aria-pressed:opacity-100",
										)}
									>
										<span
											data-slot="legend-swatch"
											className="size-2 rounded-[2px]"
											style={{ background: LEVEL_COLOR[l] }}
										/>
										{LEVEL_LABEL[l]}
										<span className="font-mono text-[11.5px] text-fg3">
											{volume.data === undefined && !backend.impossible ? "—" : formatCount(n)}
										</span>
									</ToggleGroupItem>
								);
							})}
						</ToggleGroup>
						{volumeError !== null ? (
							<PartialError title="Couldn’t load log volume" error={volumeError} onRetry={volume.refetch} />
						) : (
							<>
								{volume.isLoading || environmentLoading ? (
									<Skeleton className={cn("w-full", VOLUME_BARS_HEIGHT)} />
								) : (
									<VolumeBars
										buckets={buckets}
										label="Log volume over the selected range. Arrow keys move between bars, Enter zooms in."
										onPick={(i) => {
											setRange({ kind: "absolute", from: chartStart + i * bw, to: chartStart + (i + 1) * bw });
										}}
									/>
								)}
								<TimeAxis from={chartStart} to={chartEnd} />
							</>
						)}
					</section>

					<section
						aria-label="Log lines"
						aria-busy={logs.isPlaceholderData}
						inert={logs.isPlaceholderData}
						className={cn("flex min-w-0 flex-col rounded-card bg-panel", logs.isPlaceholderData && "opacity-50")}
					>
						{held > 0 && (
							<button
								type="button"
								onClick={() => {
									setFreezeTs(allTail[0]?.ts ?? nowMs);
									setView(0, selectedKey);
								}}
								className="flex h-7.5 w-full items-center justify-center gap-1.5 rounded-t-card bg-ok-bg font-medium text-ok-fg hover:brightness-[0.97]"
							>
								<ArrowUpIcon className="size-[13px]" />
								{held} {held === 1 ? "new line" : "new lines"}
							</button>
						)}
						{error !== null && (
							<div className="p-3">
								<PartialError title="Couldn’t load logs" error={error} onRetry={retryFailedRead} />
							</div>
						)}
						<LogTable
							rows={pageRows}
							attributes={attributes}
							columns={columns}
							dated={spanMs > DAY_MS}
							selectedKey={selRow?.key ?? null}
							words={freeWords}
							highlightAfter={tail ? nowMs - FRESH_MS : null}
							loading={isLoading}
							empty={
								tailError !== null ? null : tail ? (
									<div className="px-3 py-6 text-fg3">Waiting for new logs…</div>
								) : query !== "" ? (
									<div className="px-6 py-7 text-center text-[13px] text-fg3">No lines match these filters.</div>
								) : null
							}
							onSelect={(key) => {
								select(key === selRow?.key ? null : key);
							}}
							onColumns={setColumns}
							widths={widths}
							onWidths={(next) => {
								void setParams({ widths: next });
							}}
						/>
						<Pager
							label={
								rows.length > 0 ? (
									<>
										{`${formatCount(curPage * size + 1)}–${formatCount(Math.min(rows.length, (curPage + 1) * size))} of ${formatCount(rows.length)}${truncated ? "+" : ""} loaded`}
										{truncated && volume.data !== undefined && inRange > rows.length && (
											<span className="text-fg3">{`, ${formatCount(inRange)} lines in range, up to ${formatCount(BATCH)} per load, Older loads more`}</span>
										)}
									</>
								) : (
									"0"
								)
							}
							page={curPage}
							pages={pages}
							more={truncated}
							loading={isLoading}
							total={rows.length}
							pageSizes={LOG_PAGE_SIZES}
							pageSize={size}
							onPageSize={(n) => {
								void setParams({ size: n, page: null });
							}}
							prevLabel="Newer"
							nextLabel="Older"
							firstLabel="Newest"
							lastLabel="Oldest"
							onFirst={
								atNewest
									? null
									: () => {
											setFocusActive(false);
											pauseLive();
											if (anchor === null) setHistory(createLogHistory());
											setView(0, null);
										}
							}
							onPrev={
								canNewer
									? () => {
											setFocusActive(false);
											if (curPage > 0) setView(curPage - 1, selectedKey);
											else toNewerBatch();
										}
									: null
							}
							onNext={
								canOlder
									? () => {
											setFocusActive(false);
											if (curPage < pages - 1) setView(curPage + 1, selectedKey);
											else toOlderBatch();
										}
									: null
							}
							onLast={
								atOldest || anchor !== null || tail
									? null
									: () => {
											setFocusActive(false);
											pauseLive();
											// Lines past this batch are reachable only through cursors, so jump to the oldest batch.
											if (cutoffCursor !== null || history.older.length > 0) setHistory(oldestLogHistory());
											setView("last", null);
										}
							}
						/>
					</section>
					<Sheet
						open={selRow !== undefined}
						onOpenChange={(open) => {
							if (!open) select(null);
						}}
					>
						<SheetContent
							ref={drawerRef}
							size="wide"
							resizeKey="log"
							showCloseButton={false}
							initialFocus={drawerRef}
							onKeyDown={onListKeyDown}
						>
							{shownRow !== undefined && (
								<LogDetail
									key={shownRow.key}
									row={shownRow}
									title={SheetTitle}
									words={freeWords}
									columns={columns}
									onColumns={setColumns}
									onPrev={
										selIdx > 0
											? () => {
													select(rows[selIdx - 1]?.key ?? null);
												}
											: null
									}
									onNext={
										selIdx >= 0 && selIdx < rows.length - 1
											? () => {
													select(rows[selIdx + 1]?.key ?? null);
												}
											: null
									}
									onClose={() => {
										select(null);
									}}
								/>
							)}
						</SheetContent>
					</Sheet>
				</>
			)}
		</>
	);
}
