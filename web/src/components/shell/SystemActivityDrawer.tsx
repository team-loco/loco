import { useInfiniteQuery } from "@connectrpc/connect-query";
import { listEvents } from "@gen/loco/admin/v1/event-EventAdminService_connectquery";
import type { Event } from "@gen/loco/event/v1/event_pb";
import { parseAsString, useQueryState } from "nuqs";
import { Link } from "react-router";

import { Button } from "@/components/design/Button";
import { ErrorState } from "@/components/design/ErrorState";
import { FactChips } from "@/components/design/FactChips";
import { Skeleton } from "@/components/design/Skeleton";
import { ActivityButton, ActivityCard, ActivityPanel, EventHeader, useActivityLevel } from "./ActivityShell";
import { useNow } from "@/hooks/useNow";
import { ACTIVITY_PARAM } from "@/lib/routes";
import { clusterPath } from "@/lib/system";
import { runtimeEvent } from "@/lib/runtime-events";
import { tsMs } from "@/lib/time";
import { asSeverity } from "@/pages/observability/events";
import { EventBody } from "@/pages/observability/EventBody";
import { useFleet } from "@/pages/system/shared";

const PAGE_SIZE = 50;
const POLL_MS = 15_000;
const CLOCK_TICK_MS = 60_000;
const CLUSTER_PRODUCERS = new Set(["agent", "builder", "controller"]);

/** The cluster an event concerns: the cluster it is about, or the one whose agent, builder or controller reported it. */
function eventClusterId(event: Event): string {
	if (event.subjectType === "cluster") return event.subjectId;
	return CLUSTER_PRODUCERS.has(event.producer?.type ?? "") ? (event.producer?.id ?? "") : "";
}

/** The cards of the open drawer; it mounts, and reads events, clusters and the clock, only while the drawer is open. */
function SystemEvents() {
	const [level] = useActivityLevel();
	const nowMs = useNow(CLOCK_TICK_MS).getTime();
	const { clusters } = useFleet();
	const pages = useInfiniteQuery(
		listEvents,
		{
			pageSize: PAGE_SIZE,
			pageToken: "",
			...(level === "warn" ? { filter: { severities: ["warning", "error"] } } : {}),
		},
		{
			refetchInterval: POLL_MS,
			pageParamKey: "pageToken",
			getNextPageParam: (last) => last.nextPageToken || undefined,
		},
	);
	const { hasNextPage, isFetchingNextPage, fetchNextPage } = pages;
	if (pages.isLoading)
		return (
			<li>
				<Skeleton className="h-28" />
			</li>
		);
	if (pages.error !== null)
		return (
			<li>
				<ErrorState
					error={pages.error}
					what="system activity"
					rpc={listEvents}
					scope="installation"
					onRetry={async () => await pages.refetch()}
				/>
			</li>
		);
	const events = (pages.data?.pages ?? []).flatMap((page) => page.events);
	const clusterNames = new Map(clusters.map((cluster) => [cluster.id, cluster.name]));
	return (
		<>
			{events.map((event) => {
				const clusterId = eventClusterId(event);
				const cluster = clusterNames.get(clusterId);
				return (
					<ActivityCard key={event.id}>
						<EventHeader
							type={event.type}
							severity={asSeverity(event.severity)}
							ts={tsMs(event.occurredAt)}
							nowMs={nowMs}
						/>
						<span className="text-[15.5px] font-medium">{event.title}</span>
						<EventBody event={runtimeEvent(event)} className="text-[12px] text-fg2" />
						<FactChips
							facts={[
								...(event.orgName === "" ? [] : [{ label: "Organization", value: event.orgName }]),
								...(cluster === undefined ? [] : [{ label: "Cluster", value: cluster }]),
							]}
						/>
						{cluster !== undefined && (
							<div className="mt-0.5 flex">
								<Button
									variant="outline"
									nativeButton={false}
									render={<Link to={clusterPath(clusterId)} />}
									className="h-7 bg-background px-2.5 text-[12.5px]"
								>
									Open {cluster}
								</Button>
							</div>
						)}
					</ActivityCard>
				);
			})}
			{hasNextPage && (
				<li className="flex justify-center">
					<Button
						variant="ghost"
						disabled={isFetchingNextPage}
						onClick={() => {
							void fetchNextPage();
						}}
					>
						Show more
					</Button>
				</li>
			)}
		</>
	);
}

/** The System area's activity drawer: the events of every organization and of the installation, newest first. */
export function SystemActivityDrawer() {
	const [activity, setActivity] = useQueryState(ACTIVITY_PARAM, parseAsString);
	const [level, setLevel] = useActivityLevel();
	const open = activity !== null;
	return (
		<>
			<ActivityButton
				label="System activity"
				open={open}
				onOpen={() => {
					void setActivity("");
				}}
			/>
			<ActivityPanel
				open={open}
				onOpenChange={(next) => {
					void setActivity(next ? "" : null);
					if (!next) void setLevel(null);
				}}
				title="System activity"
				closeLabel="Close system activity"
				level={level}
				onLevelChange={(next) => {
					void setLevel(next, { history: "replace" });
				}}
			>
				<SystemEvents />
			</ActivityPanel>
		</>
	);
}
