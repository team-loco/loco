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

const HOUR_MS = 3_600_000;
const MAX_EXTEND_HOURS = 720;

/** The `hours` to ask for so a preview lives EXTEND_HOURS past its current expiry; the API counts from now. */
export function extendHours(expiresAtMs: number, nowMs: number): number {
	const left = Math.max(0, Math.ceil((expiresAtMs - nowMs) / HOUR_MS));
	return Math.min(MAX_EXTEND_HOURS, left + EXTEND_HOURS);
}
