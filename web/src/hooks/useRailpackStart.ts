import { useQuery } from "@connectrpc/connect-query";
import { getBuild } from "@gen/loco/build/v1/build-BuildService_connectquery";
import type { BuildSource } from "@gen/loco/deployment/v1/deployment_pb";
import type { Source } from "@gen/loco/github/v1/github_pb";

import { retrying, useHeldError } from "@/hooks/useHeldError";
import { BUILD_OUTPUT_TYPE } from "@/lib/github-source";
import { railpackStart, sourceStart, type RailpackStart } from "@/lib/start-command";
import { isBuildFinished } from "@/pages/resource/builds";

const BUILD_POLL_MS = 15_000;

export interface RailpackQuery {
	/** Undefined for an image that Railpack does not build. */
	start: RailpackStart | undefined;
	loading: boolean;
	/** Why the build could not be read, while none of it is loaded. */
	error: Error | null;
	refetch: () => Promise<unknown>;
}

/** How the image of `build` starts when Railpack makes it; without a build, what the saved source tells. */
export function useRailpackStart(build: BuildSource | undefined, source?: Source): RailpackQuery {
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
	const error = useHeldError(query.error, retrying(query));
	const built = query.data?.build;
	let start: RailpackStart | undefined;
	if (built !== undefined) start = railpackStart(built);
	else if (build === undefined && source !== undefined) start = sourceStart(source);
	return {
		start,
		loading: query.isLoading && error === null,
		error: built === undefined ? error : null,
		refetch: query.refetch,
	};
}
