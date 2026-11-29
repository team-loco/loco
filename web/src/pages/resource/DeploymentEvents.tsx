import { useQuery } from "@connectrpc/connect-query";
import { Code, ConnectError } from "@connectrpc/connect";
import { listEvents } from "@gen/loco/event/v1/event-EventService_connectquery";
import type { Deployment } from "@gen/loco/deployment/v1/deployment_pb";
import type { Timestamp } from "@bufbuild/protobuf/wkt";
import { useRef } from "react";
import { Link } from "react-router";

import { Button } from "@/components/design/Button";
import { EventStreamNotice } from "@/components/design/EventStreamNotice";
import { StatusGlyph } from "@/components/design/StatusGlyph";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useCoalescedRefresh } from "@/hooks/useCoalescedRefresh";
import { useEventSubscription } from "@/hooks/useEventSubscription";
import { getErrorMessage } from "@/lib/error-handler";
import { runtimeEvent } from "@/lib/runtime-events";
import { observabilityPath } from "@/lib/routes";
import { maybeTsMs } from "@/lib/time";
import { useTimePreferences } from "@/lib/use-time-preferences";
import { asSeverity, eventSummary, producerText, severityStyle } from "@/pages/observability/events";

import { formatFullTime } from "./format";

const EVENT_LIMIT = 20;
const REFRESH_MS = 2_000;

/** The latest operational events of one deployment, newest first, kept current by the event stream. */
export function DeploymentEvents({ deployment, workspaceId }: { deployment: Deployment; workspaceId: string }) {
	const { activeOrgId } = useOrgWorkspace();
	const timePref = useTimePreferences();
	const orgId = activeOrgId ?? "";
	const scope = { orgId, workspaceId, resourceId: deployment.resourceId, deploymentId: deployment.id };
	const enabled = orgId !== "";
	const history = useQuery(listEvents, { ...scope, pageSize: EVENT_LIMIT }, { enabled });
	const pokeRefresh = useCoalescedRefresh(history.refetch, REFRESH_MS, enabled, deployment.id);
	// The stream's first refresh is its connection; the history was just read.
	const connectedRef = useRef(false);
	const refresh = () => {
		if (connectedRef.current) pokeRefresh();
		connectedRef.current = true;
	};
	const historyReady = history.isSuccess && history.isFetchedAfterMount;
	const stream = useEventSubscription(scope, enabled, historyReady ? history.data.streamCursor : "", refresh);
	if (history.error instanceof ConnectError && history.error.code === Code.PermissionDenied) return null;
	const timeLabel = (ts: Timestamp | undefined): string => {
		const ms = maybeTsMs(ts);
		return ms === undefined ? "" : formatFullTime(ms, false, timePref);
	};
	const items = (history.data?.events ?? []).map((e) => {
		const item = runtimeEvent(e);
		return { ...item, time: timeLabel(item.timestamp) };
	});
	const allHref = observabilityPath(orgId, workspaceId, "events", { q: `@deployment:${deployment.id}` });
	return (
		<section aria-label="Deployment events" className="flex min-w-0 flex-col gap-2">
			<div className="flex items-center justify-between gap-3">
				<h3 className="m-0 text-[12.5px] font-medium text-fg2">Events</h3>
				<Button variant="link" nativeButton={false} render={<Link to={allHref} />}>
					All events
				</Button>
			</div>
			<EventStreamNotice error={stream.error} onRetry={stream.retry} />
			<EventList items={items} error={history.error} pending={history.isPending} />
		</section>
	);
}

function EventList({
	items,
	error,
	pending,
}: {
	items: readonly (ReturnType<typeof runtimeEvent> & { time: string })[];
	error: Error | null;
	pending: boolean;
}) {
	if (error !== null) {
		return (
			<p role="status" className="m-0 text-[12.5px] text-warn-fg">
				{getErrorMessage(error, "Failed to load events")}
			</p>
		);
	}
	if (items.length === 0) {
		return <p className="m-0 text-[12.5px] text-fg3">{pending ? "Loading events…" : "No events yet."}</p>;
	}
	return (
		<ul className="m-0 flex list-none flex-col gap-1.5 p-0">
			{items.map((e) => (
				<li key={e.id} className="flex min-w-0 items-start gap-2.5 text-[12.5px]">
					<StatusGlyph glyph={severityStyle(asSeverity(e.severity)).glyph} className="mt-0.5 size-3.5 shrink-0" />
					<span className="flex min-w-0 flex-col gap-0.5">
						<span className="flex flex-wrap items-baseline gap-x-2">
							<span className="text-foreground">{e.title}</span>
							{e.time !== "" && <span className="font-mono text-[11.5px] text-fg3">{e.time}</span>}
						</span>
						<span className="font-mono text-[11.5px] break-words text-fg3">
							{producerText(e.event, e.region)}
							{eventSummary(e) === "" ? "" : ` · ${eventSummary(e)}`}
						</span>
					</span>
				</li>
			))}
		</ul>
	);
}
