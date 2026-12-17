import { type Environment, EnvironmentKind } from "@gen/loco/environment/v1/environment_pb";
import type { Preview } from "@gen/loco/preview/v1/preview_pb";

/** The environments people made, without the previews Loco makes and deletes itself. */
export function standardEnvironments(environments: Environment[]): Environment[] {
	return environments.filter((e) => e.kind !== EnvironmentKind.PREVIEW);
}

/** What a preview runs: a repository's pull request, or a ref deployed from the CLI. */
export function previewSource(preview: Preview): string {
	if (preview.pullRequest !== undefined) return `${preview.repository} #${preview.pullRequest.toString()}`;
	return preview.ref;
}

/** Hours one Extend adds to a preview's life. */
export const EXTEND_HOURS = 24;
