import type { ClusterStorage } from "@gen/loco/admin/v1/storage_pb";

import { PartialError } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { formatBinary } from "@/lib/bucket";
import { formatCount, pluralize } from "@/lib/format";
import { storageProblemsPath } from "@/lib/system";

import { Fact } from "./shared";
import { Backups, ObjectStoreSummary, ProblemLink, SilentSince, CountedAt, Warnings } from "./StorageValues";
import { clusterWarnings } from "./storage-model";
import { useClusterStorage } from "./useStorage";
import { VolumePools } from "./VolumePools";

/** The volumes, backups and buckets of one cluster. A removed cluster has none. */
export function ClusterStorageSection({ clusterId }: { clusterId: string }) {
	const storage = useClusterStorage();
	const cluster = storage.clusters.find((c) => c.clusterId === clusterId);
	if (storage.isLoading) {
		return (
			<Section title="Storage">
				<Skeleton className="m-5 h-16" />
			</Section>
		);
	}
	if (storage.error !== null) {
		return (
			<Section title="Storage">
				<div className="p-5">
					<PartialError
						title="Couldn’t load cluster storage"
						error={storage.error}
						onRetry={async () => await storage.refetch()}
					/>
				</div>
			</Section>
		);
	}
	if (cluster === undefined) return null;
	return (
		<Section title="Storage" meta={<CountedAt ts={storage.countedAt} />}>
			<div className="px-5 pt-4 empty:hidden">
				<Warnings words={clusterWarnings(cluster, false)} />
			</div>
			{cluster.silentSince !== undefined && (
				<div className="px-5 pt-4">
					<SilentSince ts={cluster.silentSince} />
				</div>
			)}
			<dl className="m-0 grid grid-cols-[repeat(auto-fill,minmax(180px,1fr))] gap-x-6 gap-y-5 p-5">
				<Fact label="Volumes">
					<Volumes cluster={cluster} counted={storage.counted} />
				</Fact>
				<Fact label="Backups">
					<Backups cluster={cluster} />
				</Fact>
				<Fact label="Buckets">
					{storage.counted ? (
						formatCount(Number(cluster.bucketCount))
					) : (
						<span className="text-fg3">Not counted yet</span>
					)}
				</Fact>
				<Fact label="Object store">
					<ObjectStoreSummary cluster={cluster} unavailable={storage.metricsUnavailable} />
				</Fact>
				<Fact label="Problems">
					{!storage.counted ? (
						<span className="text-fg3">Not counted yet</span>
					) : cluster.problemCount === 0n ? (
						<span className="text-fg3">None</span>
					) : (
						<ProblemLink to={storageProblemsPath({ cluster: clusterId })}>
							{formatCount(Number(cluster.problemCount))}
						</ProblemLink>
					)}
				</Fact>
			</dl>
			{cluster.volumePools.length > 0 && <VolumePools pools={cluster.volumePools} />}
		</Section>
	);
}

/** The cluster's volumes and their size; a cluster with volumes off can still hold some. */
function Volumes({ cluster, counted }: { cluster: ClusterStorage; counted: boolean }) {
	const off = <span className="block text-fg3">Off</span>;
	if (!counted) return cluster.volumesEnabled ? <span className="text-fg3">Not counted yet</span> : off;
	if (!cluster.volumesEnabled && cluster.volumeCount === 0n) return off;
	return (
		<>
			{pluralize(Number(cluster.volumeCount), "volume")}
			{cluster.volumeCount > 0n && (
				<span className="block text-[12.5px] text-fg3">{formatBinary(Number(cluster.volumeBytes))}</span>
			)}
			{!cluster.volumesEnabled && off}
		</>
	);
}
