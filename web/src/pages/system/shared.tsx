import { createConnectQueryKey, useQuery } from "@connectrpc/connect-query";
import type { Timestamp } from "@bufbuild/protobuf/wkt";
import { listClusters } from "@gen/loco/cluster/v1/cluster-ClusterAdminService_connectquery";
import { getOrg, getOrgLimits } from "@gen/loco/org/v1/org-OrgService_connectquery";
import { listOrgs } from "@gen/loco/admin/v1/org-OrgAdminService_connectquery";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import type { Organization } from "@gen/loco/org/v1/org_pb";
import type { QueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { useTimePreferences } from "@/lib/useTimePreferences";

import { StatusBadge, type StatusStyle } from "@/components/design/StatusBadge";
import { clusterState, regionCounts, STATE_LABEL, type ClusterState } from "@/lib/system";
import { formatDateTime, formatMonthDayYear, maybeTsMs, timeZoneLabel } from "@/lib/time";
import { retrying, useHeldError } from "@/hooks/useHeldError";

const POLL_MS = 30_000;

const STATE_GLYPH: Record<ClusterState, StatusStyle["glyph"]> = {
	healthy: "ok",
	degraded: "warn",
	unhealthy: "err",
	"not-reporting": "err",
	"never-reported": "draft",
	paused: "off",
	removed: "off",
};

export function ClusterStateBadge({ state }: { state: ClusterState }) {
	return <StatusBadge glyph={STATE_GLYPH[state]} label={STATE_LABEL[state]} />;
}

/** Uses the same time preferences as the rest of the dashboard. */
export function SystemTime({ ts }: { ts: Timestamp | undefined }) {
	const pref = useTimePreferences();
	const ms = maybeTsMs(ts);
	if (ms === undefined) return <span className="text-fg3">Never</span>;
	return (
		<time
			dateTime={new Date(ms).toISOString()}
			title={`${formatDateTime(ms, true, false, pref)} ${timeZoneLabel(ms, pref)}`}
			className="font-mono text-[12.5px]"
		>
			{formatDateTime(ms, true, false, pref)} {timeZoneLabel(ms, pref)}
		</time>
	);
}

/** The clusters, their regions and the API version, refreshed every 30 seconds. */
export function useFleet() {
	const clusters = useQuery(listClusters, {}, { refetchInterval: POLL_MS });
	const config = useQuery(getConfig, {});
	const error = useHeldError(clusters.error, retrying(clusters));
	const list = clusters.data?.clusters ?? [];
	return {
		clusters: list,
		regions: regionCounts(list),
		apiVersion: config.data?.apiVersion ?? "",
		isLoading: clusters.isLoading && error === null,
		error,
		refetch: clusters.refetch,
		stateOf: clusterState,
	};
}

export async function refreshFleet(queryClient: QueryClient): Promise<void> {
	await queryClient.invalidateQueries({
		queryKey: createConnectQueryKey({ schema: listClusters, cardinality: undefined }),
	});
}

/** Whether the organization is suspended, with the reason on hover. */
export function OrgStateBadge({ org }: { org: Organization }) {
	if (org.suspendedAt === undefined) return <StatusBadge glyph="ok" label="Active" />;
	return (
		<span title={org.suspensionReason}>
			<StatusBadge glyph="warn" label="Suspended" />
		</span>
	);
}

/** A date in the viewer's preferred time zone. */
export function SystemDate({ ts }: { ts: Timestamp | undefined }) {
	const pref = useTimePreferences();
	const ms = maybeTsMs(ts);
	if (ms === undefined) return <span className="text-fg3">Unknown</span>;
	return <time dateTime={new Date(ms).toISOString()}>{formatMonthDayYear(ms, pref)}</time>;
}

/** Reloads what the Organizations pages show after a change to an organization. */
export async function refreshOrgs(queryClient: QueryClient): Promise<void> {
	await Promise.all([
		queryClient.invalidateQueries({ queryKey: createConnectQueryKey({ schema: listOrgs, cardinality: undefined }) }),
		queryClient.invalidateQueries({ queryKey: createConnectQueryKey({ schema: getOrg, cardinality: undefined }) }),
		queryClient.invalidateQueries({
			queryKey: createConnectQueryKey({ schema: getOrgLimits, cardinality: undefined }),
		}),
	]);
}

/** A labelled value in a details list. */
export function Fact({ label, children }: { label: string; children: ReactNode }) {
	return (
		<div className="flex min-w-0 flex-col gap-1">
			<dt className="text-[12.5px] text-fg3">{label}</dt>
			<dd className="m-0 min-w-0 text-[13.5px]">{children}</dd>
		</div>
	);
}
