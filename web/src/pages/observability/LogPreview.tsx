import { functionalUpdate } from "@tanstack/react-table";
import { type ReactNode, useState } from "react";
import { Link } from "react-router";

import { PartialError } from "@/components/design/ErrorState";
import { Button } from "@/components/design/Button";
import { type DataColumn, DataTable, useDataTable } from "@/components/design/DataTable";
import { Sheet, SheetContent, SheetTitle } from "@/components/design/Sheet";
import { Skeleton } from "@/components/design/Skeleton";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useNow } from "@/hooks/useNow";
import { isRefused, useQueryLogs } from "@/hooks/useQueryLogs";
import { getErrorMessage } from "@/lib/error-handler";
import { AROUND_MS, aroundWindow, HOUR_MS } from "@/lib/obs-time";
import { msToTimestamp } from "@/lib/time";

import { ObsProvider, type ObsResource, useObs } from "./context";
import { LevelBadge } from "./format";
import { LogDetail } from "./LogDetail";
import { MessageCell, TimeCell } from "./LogTable";
import { parseQuery, type Token } from "./query";
import { type LogRow, toRows } from "./rows";

const PREVIEW_LINES = 4;
/** Lines fetched, so folding identical lines still leaves PREVIEW_LINES rows. */
const FETCHED_LINES = 4 * PREVIEW_LINES;
const REFRESH_MS = 15_000;
const NO_RESOURCES = new Map<string, ObsResource>();

/** A preview row for `repeats` identical consecutive lines, shown as the newest; `cut` when older ones may follow. */
type PreviewRow = LogRow & { repeats: number; cut: boolean };

function foldRepeats(rows: LogRow[], cut: boolean): PreviewRow[] {
	const folded: PreviewRow[] = [];
	for (const row of rows) {
		const last = folded.at(-1);
		const sameSource = last?.resourceId === row.resourceId && last.replica === row.replica;
		const same = sameSource && last.message === row.message && last.level === row.level;
		if (same) folded.pop();
		folded.push({ ...row, repeats: same ? last.repeats + 1 : 1, cut: cut && folded.length === 0 });
	}
	return folded;
}

const COLUMNS: DataColumn<PreviewRow>[] = [
	{
		id: "time",
		header: "Time",
		size: 120,
		enableHiding: false,
		meta: { fit: true, locked: true, cellClassName: "items-start" },
		cell: ({ row }) => <TimeCell row={row.original} dated={false} />,
	},
	{
		id: "level",
		header: "Level",
		size: 80,
		enableHiding: false,
		meta: { fit: true, locked: true, hideOnMobile: true, cellClassName: "items-start" },
		cell: ({ row }) => <LevelBadge level={row.original.level} />,
	},
	{
		id: "message",
		header: "Message",
		size: 160,
		minSize: 160,
		enableHiding: false,
		meta: { grow: true, locked: true, cellClassName: "items-start" },
		cell: ({ row }) => (
			<span className="flex min-w-0 flex-col gap-0.5">
				<MessageCell row={row.original} words={[]} wrap />
				{row.original.repeats > 1 && (
					<span className="text-[11px] text-fg3">{`Repeated ${row.original.repeats.toString()}${row.original.cut ? "+" : ""} times`}</span>
				)}
			</span>
		),
	},
];

const SKELETON = (
	<div className="grid w-full grid-cols-[112px_72px_minmax(0,1fr)] items-center gap-3">
		<Skeleton className="h-3 w-[84px]" />
		<Skeleton className="h-3 w-11" />
		<Skeleton className="h-3 w-[70%]" />
	</div>
);

/**
 * The newest lines of a log query in the Logs table's rows: within five minutes of `at`, or the last `spanMs`
 * without it. Lines stay on screen while newer ones load, and a row opens its details in the Logs page's drawer.
 * A query the server refuses shows the server's message.
 */
export function LogPreview({
	label,
	workspaceId,
	environmentId,
	resourceIds,
	query,
	at,
	spanMs = HOUR_MS,
	enabled = query !== "",
	live = true,
	linkQuery = query,
	href,
	empty,
}: {
	label: string;
	workspaceId: string;
	environmentId: string;
	/** Empty reads every resource of the environment. */
	resourceIds: string[];
	query: string;
	at: number | undefined;
	spanMs?: number;
	/** Whether the lines are to be read; an empty query reads nothing unless this says so. */
	enabled?: boolean;
	/** Whether the lines reload as they age. */
	live?: boolean;
	/** The query the Logs page needs to show the same lines. */
	linkQuery?: string;
	/** The query's lines on the Logs page. */
	href: string | undefined;
	/** Shown when the query has no lines. */
	empty: ReactNode;
}) {
	const { activeOrgId } = useOrgWorkspace();
	const [opened, setOpened] = useState<PreviewRow | null>(null);
	// Column widths stay with this table; the preview's columns are fixed, so nothing is stored.
	const [widths, setWidths] = useState<Record<string, number>>({});
	const nowMs = useNow(REFRESH_MS).getTime();
	const end = at === undefined ? undefined : at + AROUND_MS;
	// A window that reaches the present keeps one query key and reloads to pick up new lines.
	const reachesNow = end === undefined || end > nowMs;
	const logs = useQueryLogs({
		workspaceId,
		environmentId,
		resourceIds,
		spanMs: at === undefined ? spanMs : 2 * AROUND_MS,
		...(at === undefined ? {} : { startTime: msToTimestamp(at - AROUND_MS) }),
		...(reachesNow ? { refetchMs: REFRESH_MS } : { endTime: msToTimestamp(end) }),
		query,
		limit: FETCHED_LINES,
		enabled: enabled && live,
		keepPrevious: true,
	});
	const rows = foldRepeats(toRows(logs.entries.toReversed(), NO_RESOURCES), logs.olderCursor !== "").slice(
		-PREVIEW_LINES,
	);
	const table = useDataTable("log-preview", {
		columns: COLUMNS,
		data: rows,
		getRowId: (row) => row.key,
		state: { columnSizing: widths },
		onColumnSizingChange: (updater) => {
			setWidths(functionalUpdate(updater, widths));
		},
	});
	const openedIndex = opened === null ? -1 : rows.findIndex((row) => row.key === opened.key);
	return (
		<div className="flex min-w-0 flex-col gap-1.5">
			<div
				data-slot="log-preview"
				className="overflow-hidden rounded-lg bg-background ring-1 ring-line [--card-bg:var(--bg)]"
			>
				<DataTable
					table={table}
					label={label}
					showHeader={false}
					ruled
					className="text-[12px] [--row-h:30px] [&_td]:py-1"
					loading={enabled && logs.isPending}
					skeleton={SKELETON}
					skeletonRows={2}
					empty={
						logs.error === null ? (
							<div className="px-3 py-2.5 font-mono text-[11.5px] whitespace-pre-wrap text-fg3 [overflow-wrap:anywhere]">
								{empty}
							</div>
						) : (
							<div className="p-2">
								<PartialError
									title="Couldn’t load logs"
									{...(isRefused(logs.error) ? { detail: getErrorMessage(logs.error) } : {})}
									error={logs.error}
									onRetry={logs.refetch}
								/>
							</div>
						)
					}
					activeRowId={opened?.key ?? null}
					onRowClick={(row) => {
						setOpened(row.original);
					}}
				/>
			</div>
			{href !== undefined && (
				<Button variant="link" className="self-end" nativeButton={false} render={<Link to={href} />}>
					Open in Logs
				</Button>
			)}
			<Sheet
				open={opened !== null}
				onOpenChange={(open) => {
					if (!open) setOpened(null);
				}}
			>
				<SheetContent size="wide" resizeKey="log" showCloseButton={false}>
					{opened !== null && activeOrgId !== null && (
						<ObsProvider orgId={activeOrgId} workspaceId={workspaceId} view="logs">
							<PreviewLogDetail
								row={opened}
								query={linkQuery}
								onPrev={
									openedIndex > 0
										? () => {
												setOpened(rows[openedIndex - 1] ?? null);
											}
										: null
								}
								onNext={
									openedIndex >= 0 && openedIndex < rows.length - 1
										? () => {
												setOpened(rows[openedIndex + 1] ?? null);
											}
										: null
								}
								onClose={() => {
									setOpened(null);
								}}
							/>
						</ObsProvider>
					)}
				</SheetContent>
			</Sheet>
		</div>
	);
}

/** The Logs page's drawer for one preview line; its filters and jumps open the Logs page around the line. */
function PreviewLogDetail({
	row,
	query,
	onPrev,
	onNext,
	onClose,
}: {
	row: LogRow;
	query: string;
	onPrev: (() => void) | null;
	onNext: (() => void) | null;
	onClose: () => void;
}) {
	const { goTo, resourceById } = useObs();
	const parsed = parseQuery(query);
	const resource = resourceById.get(row.resourceId);
	const named = resource === undefined ? row : { ...row, resourceName: resource.slug, color: resource.color };
	const openLogs = (tokens: Token[]) => {
		goTo("logs", { range: aroundWindow(row.ts, Date.now()), tokens, text: parsed.text, focusTs: row.ts });
	};
	return (
		<LogDetail
			key={row.key}
			row={named}
			title={SheetTitle}
			words={[]}
			columns={[]}
			onPrev={onPrev}
			onNext={onNext}
			onClose={onClose}
			onFilterToken={(token) => {
				openLogs([...parsed.tokens, token]);
			}}
			onAround={() => {
				openLogs(parsed.tokens);
			}}
		/>
	);
}
