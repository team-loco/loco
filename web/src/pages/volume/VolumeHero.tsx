import { useQuery } from "@connectrpc/connect-query";
import { getResource } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { Resource, VolumeUser } from "@gen/loco/resource/v1/resource_pb";
import type { VolumeSpec } from "@gen/loco/deployment/v1/volume_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";
import type { ReactNode } from "react";
import { Link } from "react-router";

import { PartialError } from "@/components/design/ErrorState";
import { RetentionRing } from "@/components/design/RetentionRing";
import { Skeleton } from "@/components/design/Skeleton";
import { VolumeTank } from "@/components/design/VolumeTank";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useHeldRead } from "@/hooks/useHeldError";
import { useMyScopes } from "@/hooks/useMyScopes";
import { useVolumeRetentionMs } from "@/hooks/useVolumeRetention";
import { formatBinary } from "@/lib/bucket";
import { pluralize } from "@/lib/format";
import { HOUR_MS } from "@/lib/obs-time";
import { resourcePath } from "@/lib/routes";
import { formatRelative, maybeTsMs } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { mountedVolume, sizeLabel } from "@/lib/volume";
import { dayLabel } from "@/pages/bucket/bucket-page";

import type { VolumeReadings } from "./useVolumeReadings";
import { VolumeWarnings } from "./VolumeWarnings";

/** The share of a deleted volume's level that stays drawn when its time runs out. */
const DRAINED = 0.25;
const BIG = "text-[22px] leading-tight tracking-[-0.01em]";

function Fact({ label, children }: { label: string; children: ReactNode }) {
	return (
		<div className="flex min-w-0 flex-col gap-1">
			<dt className="text-[12px] text-fg3">{label}</dt>
			<dd className="m-0 min-w-0 text-[13.5px] [overflow-wrap:anywhere]">{children}</dd>
		</div>
	);
}

/** The folder the volume is mounted at, from the run settings of the service or job that has it. */
function Folder({ user, environmentId }: { user: VolumeUser; environmentId: string }) {
	const query = useQuery(getResource, { key: { case: "resourceId", value: user.resourceId } });
	const error = useHeldRead(query);
	const resource = query.data?.resource;
	let value: ReactNode = <Skeleton role="status" aria-label="Loading the folder" className="h-4 w-24" />;
	if (resource !== undefined)
		value = <span className="font-mono">{mountedVolume(resource, environmentId)?.path ?? "—"}</span>;
	else if (error !== null)
		value = <PartialError title="Couldn’t load the folder" error={error} onRetry={query.refetch} />;
	return <Fact label="Folder">{value}</Fact>;
}

/** What the API warns about the files the service or job does not keep on the volume. */
function Warnings({ user, environmentId }: { user: VolumeUser; environmentId: string }) {
	const resource = useQuery(getResource, { key: { case: "resourceId", value: user.resourceId } }).data?.resource;
	return resource === undefined ? null : <VolumeWarnings resource={resource} environmentId={environmentId} />;
}

/** The volume as a large tank with its size, use and place. */
export function VolumeHero({
	resource,
	environmentId,
	env,
	spec,
	user,
	deleteAfterMs,
	history,
	nowMs,
}: {
	resource: Resource;
	environmentId: string;
	/** The environment's slug in links, or null for the current one. */
	env: string | null;
	spec: VolumeSpec;
	user: VolumeUser | undefined;
	deleteAfterMs: number | undefined;
	history: VolumeReadings;
	nowMs: number;
}) {
	const pref = useTimePreferences();
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const { holds } = useMyScopes();
	const retention = useVolumeRetentionMs();
	const deleting = deleteAfterMs !== undefined;
	const { usage, usageError, retryUsage } = history;
	const used = usage == null ? undefined : Number(usage.usedBytes);
	const capacity = usage == null ? 0 : Number(usage.capacityBytes);
	const share = used === undefined || capacity === 0 ? undefined : used / capacity;
	const measuredMs = maybeTsMs(usage?.measuredAt);
	const leftMs = Math.max(0, (deleteAfterMs ?? nowMs) - nowMs);
	const left = retention === undefined ? undefined : Math.min(1, leftMs / retention);
	const drained = share === undefined || !deleting ? share : share * (DRAINED + (1 - DRAINED) * (left ?? 1));
	const hasWs = activeOrgId !== null && activeWorkspaceId !== null;
	const mounter = user === undefined || user.detached ? undefined : user;
	const canReadMounter =
		hasWs && mounter !== undefined && holds(activeOrgId, activeWorkspaceId, Scope.READ, mounter.resourceId);

	const attachedTo = () => {
		if (user === undefined) return <span className="text-fg3">Nothing</span>;
		if (!hasWs) return user.resourceName;
		return (
			<Link
				to={resourcePath(activeOrgId, activeWorkspaceId, user.resourceId, env === null ? {} : { env })}
				className="underline underline-offset-2"
			>
				{user.resourceName}
			</Link>
		);
	};
	const usedValue = () => {
		if (usage === undefined && usageError !== null)
			return <PartialError title="Couldn’t load how full the volume is" error={usageError} onRetry={retryUsage} />;
		if (usage === undefined) return <Skeleton role="status" aria-label="Loading space used" className="h-6 w-20" />;
		if (used === undefined) return <span className="text-fg3">Not measured yet</span>;
		return <span className={BIG}>{formatBinary(used)}</span>;
	};
	const tank = <VolumeTank used={drained} deleting={deleting} strokeWidth={0.9} className="w-[84px]" />;

	return (
		<section aria-label="Volume" className="flex flex-wrap items-center gap-x-12 gap-y-6 rounded-card bg-panel p-8">
			{deleting ? (
				<RetentionRing remaining={left} strokeWidth={1.4} className="size-40">
					{tank}
				</RetentionRing>
			) : (
				tank
			)}
			<div className="flex min-w-0 flex-1 basis-72 flex-col gap-4">
				<dl className="m-0 grid grid-cols-[repeat(auto-fill,minmax(140px,1fr))] gap-x-8 gap-y-5">
					<Fact label="Used">{usedValue()}</Fact>
					<Fact label="Size">
						<span className={BIG}>{sizeLabel(spec.sizeGib)}</span>
					</Fact>
					<Fact label="Region">
						<span className="font-mono">{spec.region}</span>
					</Fact>
					<Fact label="Attached to">{attachedTo()}</Fact>
					{canReadMounter && <Folder user={mounter} environmentId={environmentId} />}
					<Fact label="Created">{dayLabel(maybeTsMs(resource.createdAt), nowMs, pref)}</Fact>
					{deleting && (
						<Fact label="Gone for good in">
							{leftMs < HOUR_MS ? "Less than an hour" : pluralize(Math.ceil(leftMs / HOUR_MS), "hour")}
						</Fact>
					)}
				</dl>
				{canReadMounter && <Warnings user={mounter} environmentId={environmentId} />}
				{usage === null && (
					<p className="m-0 text-[13px] text-fg3">Loco measures a volume while a service or job uses it.</p>
				)}
				{measuredMs !== undefined && (
					<p className="m-0 text-[13px] text-fg3">{`Measured ${formatRelative(measuredMs, nowMs, { past: true })}`}</p>
				)}
			</div>
		</section>
	);
}
