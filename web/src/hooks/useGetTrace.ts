import { ObservabilityAdminService } from "@gen/loco/admin/v1/observability_pb";
import { useQuery, type Query } from "@tanstack/react-query";
import { createClient, type Transport } from "@connectrpc/connect";
import { createConnectQueryKey, useTransport } from "@connectrpc/connect-query";
import { scopeReady } from "./observability-scope";
import { ObservabilityService, type GetTraceResponse } from "@gen/loco/observability/v1/observability_pb";

export interface TraceScopeOptions {
	workspaceId: string;
	installation?: boolean;
	environmentId: string;
	resourceIds: string[];
	enabled?: boolean;
}

type GetTraceOptions = TraceScopeOptions & { traceId: string };

export function getTraceQueryOptions(transport: Transport, options: GetTraceOptions) {
	const { enabled = true, traceId, installation, ...scope } = options;
	const service = installation ? ObservabilityAdminService : ObservabilityService;
	const input = installation ? { traceId } : { scope, traceId };
	return {
		queryKey: installation
			? createConnectQueryKey({
					schema: ObservabilityAdminService.method.getTrace,
					transport,
					cardinality: "finite",
					input,
				})
			: createConnectQueryKey({
					schema: ObservabilityService.method.getTrace,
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
			};
		},
		enabled: enabled && scopeReady(options) && traceId !== "",
	};
}

export function useGetTrace(
	options: GetTraceOptions & {
		refetchInterval: (
			query: Query<Pick<GetTraceResponse, "spans" | "linkedFrom" | "linkedFromTruncated">>,
		) => number | false;
	},
) {
	return useQuery({ ...getTraceQueryOptions(useTransport(), options), refetchInterval: options.refetchInterval });
}
