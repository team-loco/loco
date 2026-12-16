import type { DescMethodUnary, MessageInitShape } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { useQuery, type UseQueryOptions } from "@connectrpc/connect-query";
import { useEffect, useRef } from "react";

import { useHeldWhileClosed } from "@/hooks/useHeldWhileClosed";

/**
 * Loads the page the last of tokens names, or the first page when there are none. The total comes
 * from its own one-row request per set of filters. Paging never counts again; the total counts again
 * when a list mounts and when a refetch of the same page returns different rows.
 * countInput, input by default, is the request the total and any counts beside it answer.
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
	const query = useQuery<M["input"], M["output"]>(schema, withPage(input, { pageToken: tokens.at(-1) ?? "" }), options);
	const invalid =
		onInvalidTokens !== undefined &&
		tokens.length > 0 &&
		query.error instanceof ConnectError &&
		query.error.code === Code.InvalidArgument;
	// The tokens live in the URL, which this syncs to the first page.
	useEffect(() => {
		if (invalid) onInvalidTokens();
	}, [invalid, onInvalidTokens]);
	const countRequest = withPage(countInput ?? input, { pageSize: 1, pageToken: "", includeTotalCount: true });
	const counted = useQuery<M["input"], M["output"]>(schema, countRequest, {
		enabled: countInput !== null && (options?.enabled ?? true),
		...(options?.placeholderData === undefined ? {} : { placeholderData: options.placeholderData }),
		staleTime: Infinity,
		refetchOnMount: "always",
	});
	const recount = counted.refetch;
	const shownRef = useRef<{ key: string; page: string; data: unknown } | null>(null);
	const key = JSON.stringify(countRequest, (_, value: unknown) => (typeof value === "bigint" ? String(value) : value));
	const page = tokens.at(-1) ?? "";
	useEffect(() => {
		if (query.data === undefined || query.isPlaceholderData) return;
		const last = shownRef.current;
		shownRef.current = { key, page, data: query.data };
		const samePageChanged = last?.key === key && last.page === page && last.data !== query.data;
		if (samePageChanged && countInput !== null) void recount();
	}, [query.data, query.isPlaceholderData, key, page, countInput, recount]);
	return {
		query,
		error: invalid ? null : query.error,
		/** Whether the list waits for onInvalidTokens to take it to the first page. */
		resetting: invalid,
		nextPageToken: (query.data as { nextPageToken: string } | undefined)?.nextPageToken ?? "",
		total: (counted.data as { totalCount: number } | undefined)?.totalCount,
		/** The response that carried the total, for lists that return more counts beside it. */
		counts: counted.data,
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
