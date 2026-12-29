import { PartialError } from "./ErrorState";

/** One read of a section that failed. */
export interface FailedRead {
	what: string;
	error: unknown;
	retry: () => Promise<unknown>;
}

/**
 * The one banner for every read of a section that failed. List the reads in the order the title names
 * them; each error is already held while its read retries.
 */
export function FailedReads({ failures, detail }: { failures: readonly FailedRead[]; detail?: string }) {
	const failed = failures.filter((failure) => failure.error !== null);
	const first = failed[0];
	if (first === undefined) return null;
	const retries = [...new Set(failed.map((failure) => failure.retry))];
	return (
		<PartialError
			title={`Couldn’t load ${new Intl.ListFormat("en").format(failed.map((failure) => failure.what))}`}
			error={first.error}
			{...(detail === undefined ? {} : { detail })}
			onRetry={async () => await Promise.all(retries.map(async (retry) => await retry()))}
		/>
	);
}
