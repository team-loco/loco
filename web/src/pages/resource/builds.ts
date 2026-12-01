import { BuildStatus, type Build } from "@gen/loco/build/v1/build_pb";
import type { Deployment } from "@gen/loco/deployment/v1/deployment_pb";

import type { Glyph } from "@/components/design/StatusGlyph";
import { credentialLabel, deploymentBuild, principalLabel } from "@/lib/deployment-utils";
import { shortDigest } from "@/lib/image";
import { maybeTsMs, tsMs } from "@/lib/time";
import { formatShortId } from "@/lib/utils";

const SECOND_MS = 1000;
const SECONDS_PER_MINUTE = 60;
const MINUTES_PER_HOUR = 60;
const FINISHED_LOG_MARGIN_MS = 60_000;

interface BuildStatusStyle {
	label: string;
	glyph: Glyph;
}

export function buildStatusStyle(status: BuildStatus): BuildStatusStyle {
	switch (status) {
		case BuildStatus.AWAITING_UPLOAD:
			return { label: "Awaiting upload", glyph: "draft" };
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

export function isBuildFinished(status: BuildStatus): boolean {
	return status === BuildStatus.SUCCEEDED || status === BuildStatus.FAILED || status === BuildStatus.CANCELED;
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

export function formatBuildDuration(ms: number): string {
	const totalSeconds = Math.floor(ms / SECOND_MS);
	const seconds = totalSeconds % SECONDS_PER_MINUTE;
	const totalMinutes = Math.floor(totalSeconds / SECONDS_PER_MINUTE);
	const minutes = totalMinutes % MINUTES_PER_HOUR;
	const hours = Math.floor(totalMinutes / MINUTES_PER_HOUR);
	if (hours > 0) return `${hours.toString()}h ${minutes.toString()}m`;
	if (minutes > 0) return `${minutes.toString()}m ${seconds.toString().padStart(2, "0")}s`;
	return `${seconds.toString()}s`;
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
	if (build.status !== BuildStatus.FAILED && build.status !== BuildStatus.CANCELED) return undefined;
	return build.message === "" ? undefined : build.message;
}

export function emptyBuildLogText(status: BuildStatus): string {
	if (status === BuildStatus.AWAITING_UPLOAD) return "Waiting for the CLI to upload source.";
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
