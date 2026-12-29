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
