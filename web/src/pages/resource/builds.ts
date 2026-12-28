import { BuildStatus, type Build } from "@gen/loco/build/v1/build_pb";
import type { Deployment } from "@gen/loco/deployment/v1/deployment_pb";

import type { Glyph } from "@/components/design/StatusGlyph";
import { credentialLabel, deploymentBuild, principalLabel } from "@/lib/deployment-utils";
import { shortDigest } from "@/lib/image";
import { maybeTsMs, tsMs } from "@/lib/time";
import { formatShortId } from "@/lib/utils";

const FINISHED_LOG_MARGIN_MS = 60_000;
const UNFINISHED_POLL_MS = 15_000;

interface BuildStatusStyle {
	label: string;
	glyph: Glyph;
}

export const GITHUB_SOURCE = "github";

export function buildStatusStyle(status: BuildStatus, sourceType = ""): BuildStatusStyle {
	switch (status) {
		case BuildStatus.AWAITING_UPLOAD:
			return { label: sourceType === GITHUB_SOURCE ? "Fetching source" : "Awaiting upload", glyph: "draft" };
		case BuildStatus.QUEUED:
			return { label: "Queued", glyph: "draft" };
		case BuildStatus.RUNNING:
			return { label: "Building", glyph: "spin" };
		case BuildStatus.SUCCEEDED:
			return { label: "Succeeded", glyph: "ok" };
		case BuildStatus.FAILED:
			return { label: "Failed", glyph: "err" };
		case BuildStatus.CANCELED:
			return { label: "Canceled", glyph: "off" };
		case BuildStatus.UNSPECIFIED:
			return { label: "Pending", glyph: "draft" };
	}
}

const STAGE_NOTES: Record<string, string> = {
	Fetch: "Fetching source",
	Prepare: "Preparing",
	Build: "Building the image",
	Push: "Pushing the image",
};

/** Why a queued build has not started on a cluster yet; empty for any other build. */
function waitingReason(build: Build): string {
	return build.status === BuildStatus.QUEUED && build.clusterId === undefined ? build.message : "";
}

/** What an unfinished build is doing: its stage while it runs, otherwise what it waits for; empty when nothing is known. */
export function buildNote(build: Build | undefined): string {
	if (build?.status === BuildStatus.RUNNING) return STAGE_NOTES[build.stage] ?? "Building the image";
	if (build?.status === BuildStatus.AWAITING_UPLOAD || build?.status === BuildStatus.QUEUED)
		return waitingReason(build) || buildStatusStyle(build.status, build.sourceType).label;
	return "";
}

/** What a running build is doing, why a queued one waits, or the stage a failed one stopped in; empty otherwise. */
export function buildStageNote(build: Build): string {
	if (build.status === BuildStatus.QUEUED) return waitingReason(build);
	if (build.stage === "") return "";
	if (build.status === BuildStatus.RUNNING) return buildNote(build);
	return build.status === BuildStatus.FAILED ? `in ${build.stage}` : "";
}

export function isBuildFinished(status: BuildStatus): boolean {
	return status === BuildStatus.SUCCEEDED || status === BuildStatus.FAILED || status === BuildStatus.CANCELED;
}

/** A failed or cancelled build, which no deployment can run. */
export function isBuildDead(build: Build | undefined): boolean {
	return build?.status === BuildStatus.FAILED || build?.status === BuildStatus.CANCELED;
}

/** How often to read one build again: while it is unfinished. */
export function buildPollInterval(build: Build | undefined): number | false {
	return build !== undefined && !isBuildFinished(build.status) ? UNFINISHED_POLL_MS : false;
}

export function canCancelBuild(status: BuildStatus): boolean {
	return status === BuildStatus.AWAITING_UPLOAD || status === BuildStatus.QUEUED || status === BuildStatus.RUNNING;
}

export function buildTookMs(build: Build): number | undefined {
	const started = maybeTsMs(build.startedAt);
	const finished = maybeTsMs(build.finishedAt);
	if (started === undefined || finished === undefined) return undefined;
	return Math.max(0, finished - started);
}

export function buildImageLabel(build: Build): { text: string; muted: boolean } {
	if (build.imageDeletedAt !== undefined) return { text: "deleted", muted: true };
	if (build.imageDeletionStartedAt !== undefined) return { text: "deleting", muted: true };
	const digest = build.imageDigest ?? "";
	if (digest !== "") return { text: shortDigest(digest), muted: false };
	return { text: isBuildFinished(build.status) ? "no image" : "pending", muted: true };
}

export function buildImageDigest(build: Build): string {
	const digest = build.imageDigest ?? "";
	if (digest === "") return "—";
	if (build.imageDeletedAt !== undefined) return `${digest} (deleted)`;
	if (build.imageDeletionStartedAt !== undefined) return `${digest} (deleting)`;
	return digest;
}

export function buildMessage(build: Build): string | undefined {
	const ended = build.status === BuildStatus.FAILED || build.status === BuildStatus.CANCELED;
	return (ended ? build.message : waitingReason(build)) || undefined;
}

export function emptyBuildLogText(status: BuildStatus, sourceType = ""): string {
	if (status === BuildStatus.AWAITING_UPLOAD) {
		return sourceType === GITHUB_SOURCE
			? "Downloading the source from GitHub."
			: "Waiting for the CLI to upload source.";
	}
	if (!isBuildFinished(status)) return "Waiting for build output.";
	return "No logs for this build.";
}

export type BuildLogSource =
	{ kind: "none" } | { kind: "tail"; sinceMs: number } | { kind: "query"; startMs: number; endMs: number };

export function buildLogSource(build: Build): BuildLogSource {
	if (build.status === BuildStatus.AWAITING_UPLOAD) return { kind: "none" };
	const createdMs = tsMs(build.createdAt);
	const finishedMs = maybeTsMs(build.finishedAt);
	if (!isBuildFinished(build.status) || finishedMs === undefined) return { kind: "tail", sinceMs: createdMs };
	return { kind: "query", startMs: createdMs, endMs: finishedMs + FINISHED_LOG_MARGIN_MS };
}

export function deploymentBuildId(dep: Deployment): string | undefined {
	const id = deploymentBuild(dep)?.buildId ?? "";
	return id === "" ? undefined : id;
}

interface BuildStarter {
	name: string;
	detail: string;
}

export function buildStarter(build: Build): BuildStarter {
	const who = build.requestedBy;
	const detail = credentialLabel(who?.credentialType);
	if (who?.type === "api_token") {
		if (who.name === "") return { name: `API token (${formatShortId(who.id)})`, detail: "" };
		return { name: who.name, detail };
	}
	const label = who === undefined ? "" : principalLabel(who);
	return { name: label === who?.id ? formatShortId(label) : label, detail };
}
