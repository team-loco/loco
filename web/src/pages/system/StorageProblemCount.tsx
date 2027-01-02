import { useQuery } from "@connectrpc/connect-query";
import { listStorageProblems } from "@gen/loco/admin/v1/storage-StorageAdminService_connectquery";

import { PartialError } from "@/components/design/ErrorState";
import { useHeldRead } from "@/hooks/useHeldError";
import { formatTotal } from "@/lib/paging";
import { STORAGE_PATH } from "@/lib/system";

import { ProblemLink } from "./StorageValues";
import { STORAGE_POLL_MS } from "./useStorage";

/** How many storage problems there are, linking to them; nothing when there are none. */
export function StorageProblemCount() {
	const query = useQuery(
		listStorageProblems,
		{ pageSize: 1, includeTotalCount: true },
		{ refetchInterval: STORAGE_POLL_MS },
	);
	const error = useHeldRead(query);
	if (error !== null) {
		return (
			<PartialError title="Couldn’t load storage problems" error={error} onRetry={async () => await query.refetch()} />
		);
	}
	const total = query.data?.totalCount ?? 0;
	if (total === 0) return null;
	return (
		<div className="self-start text-[13.5px]">
			<ProblemLink to={STORAGE_PATH}>
				{`${formatTotal(total)} storage ${total === 1 ? "problem" : "problems"}`}
			</ProblemLink>
		</div>
	);
}
