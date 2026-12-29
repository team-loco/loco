import type { DescMethodUnary, MessageInitShape } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { useQuery, type UseQueryOptions } from "@connectrpc/connect-query";
import { useEffect } from "react";

import { retrying, useHeldError } from "@/hooks/useHeldError";
import { useHeldWhileClosed } from "@/hooks/useHeldWhileClosed";

/**
 * Loads the page the last of tokens names, or the first page when there are none. The total comes
 * from a one-row request per set of filters, which paging reuses and which refreshes when the list
 * mounts. A list that polls counts in each of its own requests instead, so its total and rows match.
 * countInput, input by default, is the request the total and any counts beside it answer; a polled
 * list counts its own request, so its countInput may differ from input only in page fields.
 * Pass null when another response already supplies the total.
 * onInvalidTokens, when given, runs while the API rejects tokens, such as an old link's, to go back
 * to the first page; until then the rejection is no error. A request with params, such as an
 * observability query, takes the page fields in its params.
 */
export function useTokenPage<M extends DescMethodUnary>(
	schema: M,
	input: MessageInitShape<M["input"]>,
	tokens: readonly string[],
	options?: UseQueryOptions<M["output"]>,
	countInput: MessageInitShape<M["input"]> | null = input,
	onInvalidTokens?: () => void,
) {
	const polls = Boolean(options?.refetchInterval);
	const countsWithRows = countInput !== null && polls;
	const countsAlone = countInput !== null && !polls;
	const query = useQuery<M["input"], M["output"]>(
		schema,
		withPage(input, { pageToken: tokens.at(-1) ?? "", ...(countsWithRows ? { includeTotalCount: true } : {}) }),
		options,
	);
	const invalid =
		onInvalidTokens !== undefined &&
		tokens.length > 0 &&
		query.error instanceof ConnectError &&
		query.error.code === Code.InvalidArgument;
	// The tokens live in the URL, which this syncs to the first page.
	useEffect(() => {
		if (invalid) onInvalidTokens();
	}, [invalid, onInvalidTokens]);
	const error = useHeldError(invalid ? null : query.error, retrying(query));
	const counted = useQuery<M["input"], M["output"]>(
		schema,
		withPage(countInput ?? input, { pageSize: 1, pageToken: "", includeTotalCount: true }),
		{
			enabled: countsAlone && (options?.enabled ?? true),
			...(options?.placeholderData === undefined ? {} : { placeholderData: options.placeholderData }),
			...(options?.staleTime === undefined ? {} : { staleTime: options.staleTime }),
		},
	);
	const counts = countsWithRows ? query.data : counted.data;
	return {
		query,
		error,
		/** Whether the list waits for onInvalidTokens to take it to the first page. */
		resetting: invalid,
		nextPageToken: (query.data as { nextPageToken: string } | undefined)?.nextPageToken ?? "",
		total: (counts as { totalCount: number } | undefined)?.totalCount,
		/** The response that carried the total, for lists that return more counts beside it. */
		counts,
	};
}

function withPage<I extends object>(input: I, page: Record<string, unknown>): I {
	if ("params" in input) return { ...input, params: { ...(input.params as object), ...page } };
	return { ...input, ...page };
}

/**
 * The page number and label that describe the rows on screen. While placeholder rows of the previous
 * page stay up for a request in flight, the number and label of those rows stay with them.
 */
export function useShownPage(page: number, label: string, placeholder: boolean): { page: number; label: string } {
	return {
		page: useHeldWhileClosed(page, !placeholder),
		label: useHeldWhileClosed(label, !placeholder),
	};
}
