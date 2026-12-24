import { createClient } from "@connectrpc/connect";
import { createConnectQueryKey, useTransport } from "@connectrpc/connect-query";
import { useQuery } from "@tanstack/react-query";
import { GitHubService } from "@gen/loco/github/v1/github_pb";

import { firstSourceError, sourceErrors, sourceFields, type SourceForm } from "@/lib/github-source";

const SOURCE_SETTLE_MS = 600;

/**
 * The port the Dockerfile of a repository declares with EXPOSE, read once the source settles. It is only a
 * default, so a failed read counts as no port; saving the source reports what is wrong with it.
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
			return await createClient(GitHubService, transport).getExposedPort(input ?? {}, { signal });
		},
		enabled: input !== undefined,
		staleTime: Number.POSITIVE_INFINITY,
		retry: false,
	});
	return { checking: query.isFetching, port: query.data?.port };
}
