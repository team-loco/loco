import { useQuery, type Query } from "@tanstack/react-query";
import { createClient, type Transport } from "@connectrpc/connect";
import { createConnectQueryKey, useTransport } from "@connectrpc/connect-query";
import { observabilityMethod, observabilityService, scopedRequest, scopeReady } from "./observability-scope";
import type { GetTraceResponse } from "@gen/loco/observability/v1/observability_pb";
import type { TraceLinks } from "@/pages/observability/traces";

export interface TraceScopeOptions {
	workspaceId: string;
	installation?: boolean;
	environmentId: string;
	resourceIds: string[];
	enabled?: boolean;
}

type GetTraceOptions = TraceScopeOptions & { traceId: string };

export function getTraceQueryOptions(transport: Transport, options: GetTraceOptions) {
	const { enabled = true, traceId } = options;
	const service = observabilityService(options);
	const input = scopedRequest(options, { traceId });
	return {
		queryKey: createConnectQueryKey({
			schema: observabilityMethod(options, "getTrace"),
			transport,
			cardinality: "finite",
			input,
		}),
		queryFn: async ({ signal }: { signal: AbortSignal }) => {
			const response = await createClient(service, transport).getTrace(input, { signal });
			return {
				spans: response.spans,
				linkedFrom: response.linkedFrom,
				linkedFromTruncated: response.linkedFromTruncated,
				linkedTo: response.linkedTo,
				linkedToTruncated: response.linkedToTruncated,
				spansTruncated: response.spansTruncated,
				spanCount: response.spanCount,
			};
		},
		enabled: enabled && scopeReady(options) && traceId !== "",
	};
}

export function useGetTrace(
	options: GetTraceOptions & {
		refetchInterval: (
			query: Query<TraceLinks & Pick<GetTraceResponse, "spans" | "spansTruncated" | "spanCount">>,
		) => number | false;
	},
) {
	return useQuery({ ...getTraceQueryOptions(useTransport(), options), refetchInterval: options.refetchInterval });
}
