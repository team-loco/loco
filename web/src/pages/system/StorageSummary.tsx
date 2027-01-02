import { useQuery } from "@connectrpc/connect-query";
import { listStorageProblems } from "@gen/loco/admin/v1/storage-StorageAdminService_connectquery";

import { PartialError } from "@/components/design/ErrorState";
import { useHeldRead } from "@/hooks/useHeldError";
import { formatTotal } from "@/lib/paging";
import { STORAGE_PATH } from "@/lib/system";

import { fleetWarnings } from "./storage-model";
import { ProblemLink } from "./StorageValues";
import { STORAGE_POLL_MS, useClusterStorage } from "./useStorage";

/** How many storage problems and which cluster warnings there are, linking to them; nothing when there are none. */
export function StorageSummary() {
	const query = useQuery(
		listStorageProblems,
		{ pageSize: 1, includeTotalCount: true },
		{ refetchInterval: STORAGE_POLL_MS },
	);
	const error = useHeldRead(query);
	const storage = useClusterStorage();
	const total = query.data?.totalCount ?? 0;
	const count = total === 0 ? [] : [`${formatTotal(total)} storage ${total === 1 ? "problem" : "problems"}`];
	const words = [...count, ...fleetWarnings(storage.clusters, storage.metricsUnavailable)];
	return (
		<>
			{error !== null && (
				<PartialError
					title="Couldn’t load storage problems"
					error={error}
					onRetry={async () => await query.refetch()}
				/>
			)}
			{storage.error !== null && (
				<PartialError
					title="Couldn’t load cluster storage"
					error={storage.error}
					onRetry={async () => await storage.refetch()}
				/>
			)}
			{words.length > 0 && (
				<div className="flex flex-wrap gap-x-4 gap-y-1 self-start text-[13.5px]">
					{words.map((word) => (
						<ProblemLink key={word} to={STORAGE_PATH}>
							{word}
						</ProblemLink>
					))}
				</div>
			)}
		</>
	);
}
