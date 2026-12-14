import type { ReactNode } from "react";
import { Link, useNavigate } from "react-router";

import { Button } from "@/components/design/Button";
import { type DataColumn, DataTable, useDataTable } from "@/components/design/DataTable";
import { Skeleton } from "@/components/design/Skeleton";
import { useNow } from "@/hooks/useNow";
import { useQueryLogs } from "@/hooks/useQueryLogs";
import { AROUND_MS, HOUR_MS } from "@/lib/obs-time";
import { logsAtHref } from "@/lib/routes";
import { msToTimestamp } from "@/lib/time";

import type { ObsResource } from "./context";
import { LevelBadge } from "./format";
import { MessageCell, TimeCell } from "./LogTable";
import { type LogRow, toRows } from "./rows";

const PREVIEW_LINES = 4;
const REFRESH_MS = 15_000;
const NO_RESOURCES = new Map<string, ObsResource>();

const COLUMNS: DataColumn<LogRow>[] = [
	{
		id: "time",
		header: "Time",
		size: 120,
		enableHiding: false,
		meta: { fit: true, cellClassName: "items-start" },
		cell: ({ row }) => <TimeCell row={row.original} dated={false} />,
	},
	{
		id: "level",
		header: "Level",
		size: 80,
		enableHiding: false,
		meta: { fit: true, hideOnMobile: true, cellClassName: "items-start" },
		cell: ({ row }) => <LevelBadge level={row.original.level} />,
	},
	{
		id: "message",
		header: "Message",
		size: 160,
		minSize: 160,
		enableHiding: false,
		meta: { grow: true, cellClassName: "items-start" },
		cell: ({ row }) => <MessageCell row={row.original} words={[]} wrap />,
	},
];

const SKELETON = (
	<div className="grid w-full grid-cols-[112px_72px_minmax(0,1fr)] items-center gap-3">
		<Skeleton className="h-3 w-[84px]" />
		<Skeleton className="h-3 w-11" />
		<Skeleton className="h-3 w-[70%]" />
	</div>
);

/** A Logs page link that opens `row`'s details. */
function rowHref(href: string, row: LogRow): string {
	const [path, search] = logsAtHref(href, row.ts).split("?");
	const params = new URLSearchParams(search);
	params.set("log", row.key);
	return `${path ?? ""}?${params.toString()}`;
}

/**
 * The newest lines of a log query in the Logs table's rows: within five minutes of `at`, or the last hour without
 * it. Lines stay on screen while newer ones load, and a row opens its details on the Logs page.
 */
export function LogPreview({
	label,
	workspaceId,
	environmentId,
	resourceId,
	query,
	at,
	href,
	empty,
}: {
	label: string;
	workspaceId: string;
	environmentId: string;
	resourceId: string;
	query: string;
	at: number | undefined;
	/** The query's lines on the Logs page. */
	href: string | undefined;
	/** Shown when the query has no lines. */
	empty: ReactNode;
}) {
	const navigate = useNavigate();
	const nowMs = useNow(REFRESH_MS).getTime();
	const end = at === undefined ? undefined : at + AROUND_MS;
	// A window that reaches the present keeps one query key and reloads to pick up new lines.
	const open = end === undefined || end > nowMs;
	const logs = useQueryLogs({
		workspaceId,
		environmentId,
		resourceIds: [resourceId],
		spanMs: at === undefined ? HOUR_MS : 2 * AROUND_MS,
		...(at === undefined ? {} : { startTime: msToTimestamp(at - AROUND_MS) }),
		...(open ? { refetchMs: REFRESH_MS } : { endTime: msToTimestamp(end) }),
		query,
		limit: PREVIEW_LINES,
		enabled: query !== "",
		keepPrevious: true,
	});
	const table = useDataTable("log-preview", {
		columns: COLUMNS,
		data: toRows(logs.entries.toReversed(), NO_RESOURCES),
		getRowId: (row) => row.key,
	});
	return (
		<div className="flex min-w-0 flex-col gap-1.5">
			<div data-slot="log-preview" className="overflow-hidden rounded-lg bg-background ring-1 ring-line">
				<DataTable
					table={table}
					label={label}
					className="text-[12px] [--row-h:30px] [&_td]:py-1"
					loading={logs.isLoading}
					skeleton={SKELETON}
					skeletonRows={2}
					empty={
						<div className="px-3 py-2.5 font-mono text-[11.5px] whitespace-pre-wrap text-fg3 [overflow-wrap:anywhere]">
							{logs.error === null ? empty : "Failed to load logs"}
						</div>
					}
					rowAction="navigate"
					{...(href === undefined
						? {}
						: {
								onRowClick: (row: { original: LogRow }) => {
									void navigate(rowHref(href, row.original));
								},
							})}
				/>
			</div>
			{href !== undefined && (
				<Button variant="link" className="self-end" nativeButton={false} render={<Link to={href} />}>
					Open in Logs
				</Button>
			)}
		</div>
	);
}
