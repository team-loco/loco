import type { DescMethodUnary, MessageInitShape } from "@bufbuild/protobuf";
import { callUnaryMethod, createConnectQueryKey, useTransport } from "@connectrpc/connect-query";
import { useQuery } from "@tanstack/react-query";

import { useHeldRead } from "@/hooks/useHeldError";

/** How often an open page asks for new events or audit records. */
export const NEW_ROWS_CHECK_MS = 5_000;
/** The most rows one read returns. */
export const NEW_ROWS_PAGE_SIZE = 500;
/** The most reads one check makes, one after the other; the next check reads on. */
const MAX_READS = 10;

interface NewRows {
	followCursor: string;
	reload: boolean;
	more: boolean;
}

/** Reads the rows saved since followCursor, page by page, first saved first. */
export async function readNewRows<P extends NewRows>(
	followCursor: string,
	read: (followCursor: string) => Promise<P>,
): Promise<P[]> {
	const pages = [await read(followCursor)];
	for (let last = pages[0]!; last.more && pages.length < MAX_READS;) {
		last = await read(last.followCursor);
		pages.push(last);
	}
	return pages;
}

/**
 * Checks for rows the request selects that were saved after initialCursor was read, and runs onNew when there
 * are any, or with reload set when the rows already listed may be out of date. The next check waits for onNew.
 * A hidden tab and an offline browser check nothing.
 */
export function useNewRows<M extends DescMethodUnary>(
	method: M,
	request: MessageInitShape<M["input"]>,
	enabled: boolean,
	initialCursor: string,
	onNew: (reload: boolean) => Promise<unknown>,
) {
	const transport = useTransport();
	const on = enabled && initialCursor !== "";
	const check = useQuery({
		queryKey: ["new-rows", createConnectQueryKey({ schema: method, input: request, cardinality: "finite" })],
		queryFn: async ({ client, queryKey, signal }) => {
			const pages = await readNewRows(
				client.getQueryData<string>(queryKey) ?? initialCursor,
				async (followCursor) =>
					(await callUnaryMethod(
						transport,
						method,
						{ ...request, pageSize: NEW_ROWS_PAGE_SIZE, followCursor },
						{ signal },
					)) as unknown as NewRows & { events?: unknown[]; records?: unknown[] },
			);
			const reload = pages.some((page) => page.reload);
			if (reload || pages.some((page) => (page.events ?? page.records ?? []).length > 0)) await onNew(reload);
			return pages.at(-1)!.followCursor;
		},
		enabled: on,
		gcTime: 0,
		refetchInterval: NEW_ROWS_CHECK_MS,
		refetchOnWindowFocus: false,
	});
	const error = useHeldRead(check);
	return { error: on ? error : null, retry: () => void check.refetch() };
}
