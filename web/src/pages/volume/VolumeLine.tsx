import { useQuery } from "@connectrpc/connect-query";
import { getResource, listVolumeUsage } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";
import { ChevronRightIcon } from "lucide-react";
import { Link } from "react-router";

import { PartialError } from "@/components/design/ErrorState";
import { Skeleton } from "@/components/design/Skeleton";
import { VolumeTank } from "@/components/design/VolumeTank";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useHeldRead } from "@/hooks/useHeldError";
import { formatBinary } from "@/lib/bucket";
import { resourcePath } from "@/lib/routes";
import { mountedVolume } from "@/lib/volume";

const USAGE_REFRESH_MS = 60_000;

/** The attached volume in one line: its name, how full it is and the folder, opening the volume's page. */
export function VolumeLine({
	resource,
	environmentId,
	envName,
}: {
	resource: Resource;
	environmentId: string;
	envName: string | null;
}) {
	const mount = mountedVolume(resource, environmentId);
	if (mount === undefined) return null;
	return <AttachedVolume volumeId={mount.volumeId} path={mount.path} environmentId={environmentId} envName={envName} />;
}

function AttachedVolume({
	volumeId,
	path,
	environmentId,
	envName,
}: {
	volumeId: string;
	path: string;
	environmentId: string;
	envName: string | null;
}) {
	const { activeOrgId } = useOrgWorkspace();
	const volumeQuery = useQuery(getResource, { key: { case: "resourceId", value: volumeId } });
	const volumeError = useHeldRead(volumeQuery);
	const usageQuery = useQuery(
		listVolumeUsage,
		{ environmentId, resourceIds: [volumeId] },
		{ refetchInterval: USAGE_REFRESH_MS },
	);
	const usageError = useHeldRead(usageQuery);
	const volume = volumeQuery.data?.resource;
	if (volume === undefined || activeOrgId === null) {
		if (volumeError === null) return <Skeleton role="status" aria-label="Loading volume" className="h-12 w-full" />;
		return <PartialError title="Couldn’t load the volume" error={volumeError} onRetry={volumeQuery.refetch} />;
	}
	const usage = usageQuery.data?.volumes.find((measured) => measured.resourceId === volumeId);
	const used = usage === undefined ? 0 : Number(usage.usedBytes);
	const capacity = usage === undefined ? 0 : Number(usage.capacityBytes);
	const space = () => {
		if (usage !== undefined) return `${formatBinary(used)} of ${formatBinary(capacity)} used`;
		return usageQuery.data === undefined ? "" : "Not measured yet";
	};
	return (
		<>
			<Link
				to={resourcePath(activeOrgId, volume.workspaceId, volume.id, envName === null ? {} : { env: envName })}
				className="flex flex-wrap items-center gap-x-4 gap-y-1 rounded-[10px] px-5 py-3 text-[13.5px] no-underline shadow-[inset_0_0_0_1px_var(--line)] hover:bg-panel"
			>
				<span className="text-fg3">Volume</span>
				<VolumeTank used={capacity === 0 ? undefined : used / capacity} className="w-5" />
				<span className="font-medium break-all">{volume.name}</span>
				<span className="text-fg2">{space()}</span>
				<span className="min-w-0 font-mono text-[12.5px] break-all text-fg3">{path}</span>
				<ChevronRightIcon className="ml-auto size-4 text-fg3" aria-hidden="true" />
			</Link>
			{usage === undefined && usageError !== null && (
				<PartialError title="Couldn’t load how full the volume is" error={usageError} onRetry={usageQuery.refetch} />
			)}
		</>
	);
}
