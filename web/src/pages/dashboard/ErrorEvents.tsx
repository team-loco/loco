import { retrying, useHeldError } from "@/hooks/useHeldError";
import { useQuery } from "@connectrpc/connect-query";
import { listEvents } from "@gen/loco/event/v1/event-EventService_connectquery";
import type { Event } from "@gen/loco/event/v1/event_pb";
import type { DashboardWidget, ErrorEventsWidget } from "@gen/loco/user/v1/preferences_pb";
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

import { useSelection } from "./useSelections";
import { MAX_ROWS, type DashboardScope } from "./widgets";
import { GoneResources, WidgetNotes } from "./WidgetNotes";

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

/** The newest error events of the environment's last 24 hours, and warnings when the settings ask. */
export function ErrorEvents({
	widget,
	settings,
	scope,
}: {
	widget: DashboardWidget;
	settings: ErrorEventsWidget;
	scope: DashboardScope;
}) {
	const { orgId, workspaceId, environmentId, envSlug, envName, nowMs } = scope;
	const navigate = useNavigate();
	const selection = useSelection(scope, settings.resourceIds);
	const severities = settings.includeWarnings ? ["error", "warning"] : ["error"];
	const listed = useQuery(
		listEvents,
		{
			orgId,
			workspaceId,
			environmentId,
			startTime: msToTimestamp(nowMs - DAY_MS),
			readableResources: true,
			resourceIds: selection.ids,
			filter: { severities },
			pageSize: MAX_ROWS,
			includeTotalCount: true,
		},
		{ enabled: selection.ready, placeholderData: keepPreviousData, refetchInterval: POLL_MS },
	);
	// Until the chosen resources are found, the key is the one every resource is read with.
	const data = selection.ready ? listed.data : undefined;
	const events = data?.events.slice(0, settings.rows) ?? [];
	const total = data?.totalCount;
	const q = [...severities.map((s) => `severity:${s}`), ...selection.resources.map((r) => `resource:${r.slug}`)];
	const eventsHref = observabilityPath(orgId, workspaceId, "events", {
		env: envSlug,
		q: q.join(" "),
		range: DAY_MS,
	});
	const listedError = useHeldError(listed.error, retrying(listed));
	const table = useDataTable("dashboard-error-events", {
		columns: columns(nowMs),
		data: events,
		getRowId: (e) => e.id,
	});
	return (
		<Section
			title="Error events"
			meta={<WidgetNotes widget={widget} scope={scope} selection={selection} />}
			count={total === undefined ? undefined : formatTotal(total)}
			actions={
				<Button variant="outline" size="sm" nativeButton={false} render={<Link to={eventsHref} />}>
					View all
					<ArrowRightIcon />
				</Button>
			}
		>
			{selection.gone ? (
				<GoneResources />
			) : selection.error !== null ? (
				<ErrorState
					error={selection.error}
					what="error events"
					rpc={listEvents}
					onRetry={async () => await selection.retry(listed.refetch)}
				/>
			) : listedError !== null ? (
				<ErrorState
					error={listedError}
					what="error events"
					rpc={listEvents}
					onRetry={async () => await selection.retry(listed.refetch)}
				/>
			) : total === 0 ? (
				<EmptyState
					title={
						<>
							No {settings.includeWarnings ? "error or warning" : "error"} events in <InlineCode>{envName}</InlineCode>{" "}
							in the last 24 hours
						</>
					}
				/>
			) : (
				<DataTable
					table={table}
					label="Error events"
					loading={data === undefined}
					skeletonRows={3}
					rowAction="navigate"
					onRowClick={(row) => void navigate(`${eventsHref}&event=${row.original.id}`)}
				/>
			)}
		</Section>
	);
}
