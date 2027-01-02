import { useQuery } from "@connectrpc/connect-query";
import { listStorageProblems } from "@gen/loco/admin/v1/storage-StorageAdminService_connectquery";
import { Link } from "react-router";

import { PartialError } from "@/components/design/ErrorState";
import { useHeldRead } from "@/hooks/useHeldError";
import { formatTotal } from "@/lib/paging";
import { STORAGE_PATH } from "@/lib/system";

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
		<Link
			to={STORAGE_PATH}
			className="self-start text-[13.5px] text-warn-fg underline decoration-line2 underline-offset-4 hover:decoration-current"
		>
			{formatTotal(total)} storage {total === 1 ? "problem" : "problems"}
		</Link>
	);
}
