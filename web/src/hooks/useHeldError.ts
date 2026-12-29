import { useState } from "react";

/** The latest query error, kept while a later fetch runs and cleared once fetching ends without one. */
export function useHeldError<E>(error: E | null, fetching: boolean): E | null {
	const [held, setHeld] = useState<E | null>(null);
	if (error !== null && error !== held) setHeld(error);
	if (error === null && !fetching && held !== null) setHeld(null);
	return error ?? (fetching ? held : null);
}

interface Read {
	isError: boolean;
	isFetching: boolean;
	errorUpdatedAt: number;
	dataUpdatedAt: number;
}

/** A read fetching again after its last answer was an error, which a refetch with no data clears. */
export function retrying(read: Omit<Read, "isError">): boolean {
	return read.isFetching && read.errorUpdatedAt > read.dataUpdatedAt;
}

/** A read whose last answer was an error, including while it retries. */
export function failedRead(read: Read): boolean {
	return read.isError || retrying(read);
}

/** The error of one read, kept while the read retries. */
export function useHeldRead<E>(read: Omit<Read, "isError"> & { error: E | null }): E | null {
	return useHeldError(read.error, retrying(read));
}

/** The first error among reads, kept while any of them retries. */
export function useHeldReads<E>(reads: readonly (Omit<Read, "isError"> & { error: E | null })[]): E | null {
	return useHeldError(reads.find((read) => read.error !== null)?.error ?? null, reads.some(retrying));
}
