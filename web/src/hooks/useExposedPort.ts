import { createClient } from "@connectrpc/connect";
import { createConnectQueryKey, useTransport } from "@connectrpc/connect-query";
import { useQuery } from "@tanstack/react-query";
import { GitHubService } from "@gen/loco/github/v1/github_pb";

import { firstSourceError, sourceErrors, sourceFields, type SourceForm } from "@/lib/github-source";

const SOURCE_SETTLE_MS = 600;
const LOOKUP_TIMEOUT_MS = 10_000;

/**
 * The port the Dockerfile of a repository declares with EXPOSE, 0 for none, read once the source settles. A
 * branch moves, so each mount reads it again; `reading` covers only the first read of a source.
 */
export function useExposedPort(workspaceId: string, source: SourceForm | undefined) {
	const transport = useTransport();
	const readable = source !== undefined && firstSourceError(sourceErrors(source)) === null;
	const input = readable ? { workspaceId, ...sourceFields(source) } : undefined;
	const query = useQuery({
		queryKey: createConnectQueryKey({
			schema: GitHubService.method.getExposedPort,
			transport,
			cardinality: "finite",
			input: input ?? {},
		}),
		queryFn: async ({ signal }) => {
			await new Promise((resolve) => setTimeout(resolve, SOURCE_SETTLE_MS));
			signal.throwIfAborted();
			return await createClient(GitHubService, transport).getExposedPort(input ?? {}, {
				signal,
				timeoutMs: LOOKUP_TIMEOUT_MS,
			});
		},
		enabled: input !== undefined,
		retry: false,
	});
	return { reading: query.isLoading, failed: query.isLoadingError, port: query.data?.port ?? 0 };
}
