import { useQuery } from "@connectrpc/connect-query";
import { listEvents } from "@gen/loco/event/v1/event-EventService_connectquery";
import type { Event } from "@gen/loco/event/v1/event_pb";
import { keepPreviousData } from "@tanstack/react-query";
import { ArrowRightIcon } from "lucide-react";
import { Link, useNavigate } from "react-router";

import { Button } from "@/components/design/Button";
import { CellText, DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { EmptyState } from "@/components/design/EmptyState";
import { ErrorState } from "@/components/design/ErrorState";
import { InlineCode } from "@/components/design/InlineCode";
import { Section } from "@/components/design/Page";
import { formatTotal } from "@/lib/paging";
import { runtimeEvent } from "@/lib/runtime-events";
import { observabilityPath } from "@/lib/routes";
import { DAY_MS, formatRelative, msToTimestamp, tsMs } from "@/lib/time";
import { eventCause } from "@/pages/observability/events";

import type { DashboardScope } from "./widgets";

const ROWS = 5;
const POLL_MS = 30_000;

/** What happened, then the cause or the producer's own words when it gave any. */
function eventSentence(event: Event): string {
	const detail = eventCause(runtimeEvent(event)) || event.message;
	return detail === "" ? event.title : `${event.title}: ${detail}`;
}

function columns(nowMs: number): DataColumn<Event>[] {
	return [
		{
			id: "resource",
			header: "Resource",
			size: 130,
			minSize: 90,
			meta: { primary: true },
			cell: ({ row: { original: e } }) => (
				<CellText text={e.resourceName} className="text-[14px] font-medium text-foreground" />
			),
		},
		{
			id: "event",
			header: "Event",
			size: 200,
			minSize: 120,
			meta: { grow: true },
			cell: ({ row: { original: e } }) => <CellText text={eventSentence(e)} className="text-fg2" />,
		},
		{
			id: "when",
			header: "When",
			size: 80,
			minSize: 64,
			meta: { align: "end" },
			cell: ({ row: { original: e } }) => (
				<span className="font-mono text-[12px] whitespace-nowrap text-fg3">
					{formatRelative(tsMs(e.occurredAt), nowMs, { past: true })}
				</span>
			),
		},
	];
}

/** The newest error events of the environment's last 24 hours. */
export function ErrorEvents({ scope }: { scope: DashboardScope }) {
	const { orgId, workspaceId, environmentId, envSlug, envName, nowMs } = scope;
	const navigate = useNavigate();
	const listed = useQuery(
		listEvents,
		{
			orgId,
			workspaceId,
			environmentId,
			startTime: msToTimestamp(nowMs - DAY_MS),
			readableResources: true,
			filter: { severities: ["error"] },
			pageSize: ROWS,
			includeTotalCount: true,
		},
		{ placeholderData: keepPreviousData, refetchInterval: POLL_MS },
	);
	const events = listed.data?.events ?? [];
	const total = listed.data?.totalCount;
	const eventsHref = observabilityPath(orgId, workspaceId, "events", {
		env: envSlug,
		q: "severity:error",
		range: DAY_MS,
	});
	const table = useDataTable("dashboard-error-events", {
		columns: columns(nowMs),
		data: events,
		getRowId: (e) => e.id,
	});
	return (
		<Section
			title="Error events"
			count={total === undefined ? undefined : formatTotal(total)}
			actions={
				<Button variant="outline" size="sm" nativeButton={false} render={<Link to={eventsHref} />}>
					View all
					<ArrowRightIcon />
				</Button>
			}
		>
			{listed.error !== null ? (
				<ErrorState error={listed.error} what="error events" rpc={listEvents} onRetry={listed.refetch} />
			) : total === 0 ? (
				<EmptyState
					title={
						<>
							No error events in <InlineCode>{envName}</InlineCode> in the last 24 hours
						</>
					}
				/>
			) : (
				<DataTable
					table={table}
					label="Error events"
					loading={listed.isPending}
					skeletonRows={3}
					rowAction="navigate"
					onRowClick={(row) => void navigate(`${eventsHref}&event=${row.original.id}`)}
				/>
			)}
		</Section>
	);
}
