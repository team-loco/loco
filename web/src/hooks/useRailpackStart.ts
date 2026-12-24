import { useQuery } from "@connectrpc/connect-query";
import { getBuild } from "@gen/loco/build/v1/build-BuildService_connectquery";
import type { BuildSource } from "@gen/loco/deployment/v1/deployment_pb";
import type { Source } from "@gen/loco/github/v1/github_pb";

import { BUILD_OUTPUT_TYPE } from "@/lib/github-source";
import type { RailpackStart } from "@/lib/start-command";
import { isBuildFinished } from "@/pages/resource/builds";

const BUILD_POLL_MS = 15_000;

/**
 * How the image of `build` starts when Railpack built it; `start` is undefined for any other image. Before
 * anything is deployed, the saved source tells whether the first build may use Railpack.
 */
export function useRailpackStart(build: BuildSource | undefined, source?: Source) {
	const buildId = build?.type === BUILD_OUTPUT_TYPE ? (build.buildId ?? "") : "";
	const query = useQuery(
		getBuild,
		{ buildId },
		{
			enabled: buildId !== "",
			refetchInterval: ({ state }) =>
				state.data?.build !== undefined && !isBuildFinished(state.data.build.status) ? BUILD_POLL_MS : false,
		},
	);
	const built = query.data?.build;
	let start: RailpackStart | undefined;
	if (built !== undefined && built.dockerfilePath === undefined) start = { detected: built.startCommand };
	else if (build === undefined && source !== undefined && source.dockerfilePath === undefined)
		start = { detected: undefined };
	return { start, loading: query.isLoading, error: query.error, refetch: query.refetch };
}
