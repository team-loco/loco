import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { describe, expect, test } from "bun:test";
import { BuildSchema, BuildStatus } from "@gen/loco/build/v1/build_pb";

import { msToTimestamp } from "@/lib/time";

import {
	buildImageDigest,
	buildImageLabel,
	buildLogSource,
	buildMessage,
	buildNote,
	buildStageNote,
	buildStatusStyle,
	buildStarter,
	buildTookMs,
	canCancelBuild,
	emptyBuildLogText,
} from "./builds";

const BUILD_ID = "0199d1c2-0000-7000-8000-00000000b001";
const DIGEST = "sha256:7c41e9b2d6f0a18c4e00000000000000000000000000000000000000000000ff";
const CREATED_MS = 1_760_000_000_000;
const MINUTE_MS = 60_000;

function build(status: BuildStatus, fields: MessageInitShape<typeof BuildSchema> = {}) {
	return create(BuildSchema, { id: BUILD_ID, status, createdAt: msToTimestamp(CREATED_MS), ...fields });
}

describe("builds", () => {
	test("allows cancel only before a build finishes", () => {
		expect(canCancelBuild(BuildStatus.AWAITING_UPLOAD)).toBe(true);
		expect(canCancelBuild(BuildStatus.QUEUED)).toBe(true);
		expect(canCancelBuild(BuildStatus.RUNNING)).toBe(true);
		expect(canCancelBuild(BuildStatus.SUCCEEDED)).toBe(false);
		expect(canCancelBuild(BuildStatus.FAILED)).toBe(false);
		expect(canCancelBuild(BuildStatus.CANCELED)).toBe(false);
	});

	test("measures took from start to finish with seconds", () => {
		const done = build(BuildStatus.SUCCEEDED, {
			startedAt: msToTimestamp(CREATED_MS),
			finishedAt: msToTimestamp(CREATED_MS + 108_000),
		});
		const took = buildTookMs(done);
		expect(took).toBe(108_000);
		expect(buildTookMs(build(BuildStatus.RUNNING, { startedAt: msToTimestamp(CREATED_MS) }))).toBeUndefined();
	});

	test("labels the image by digest, pending or missing", () => {
		expect(buildImageLabel(build(BuildStatus.SUCCEEDED, { imageDigest: DIGEST }))).toEqual({
			text: "sha256:7c41e9b2d6f0",
			muted: false,
		});
		const deleted = build(BuildStatus.SUCCEEDED, { imageDigest: DIGEST, imageDeletedAt: msToTimestamp(CREATED_MS) });
		expect(buildImageLabel(deleted)).toEqual({ text: "deleted", muted: true });
		expect(buildImageLabel(build(BuildStatus.RUNNING))).toEqual({ text: "pending", muted: true });
		expect(buildImageLabel(build(BuildStatus.FAILED))).toEqual({ text: "no image", muted: true });
	});

	test("distinguishes deleting images from confirmed deletion", () => {
		const deleting = build(BuildStatus.SUCCEEDED, {
			imageDigest: DIGEST,
			imageDeletionStartedAt: msToTimestamp(CREATED_MS),
		});
		expect(buildImageLabel(deleting)).toEqual({ text: "deleting", muted: true });
		expect(buildImageDigest(deleting)).toBe(`${DIGEST} (deleting)`);
		const deleted = build(BuildStatus.SUCCEEDED, {
			imageDigest: DIGEST,
			imageDeletionStartedAt: msToTimestamp(CREATED_MS),
			imageDeletedAt: msToTimestamp(CREATED_MS + MINUTE_MS),
		});
		expect(buildImageLabel(deleted)).toEqual({ text: "deleted", muted: true });
		expect(buildImageDigest(deleted)).toBe(`${DIGEST} (deleted)`);
		expect(buildImageDigest(build(BuildStatus.SUCCEEDED, { imageDigest: DIGEST }))).toBe(DIGEST);
		expect(buildImageDigest(build(BuildStatus.FAILED))).toBe("—");
		expect(buildImageDigest(build(BuildStatus.SUCCEEDED, { imageDeletedAt: msToTimestamp(CREATED_MS) }))).toBe("—");
		expect(buildImageDigest(build(BuildStatus.SUCCEEDED, { imageDeletionStartedAt: msToTimestamp(CREATED_MS) }))).toBe(
			"—",
		);
	});

	test("shows the message only for failed and canceled builds", () => {
		expect(buildMessage(build(BuildStatus.FAILED, { message: "exit code 1" }))).toBe("exit code 1");
		expect(buildMessage(build(BuildStatus.CANCELED, { message: "canceled" }))).toBe("canceled");
		expect(buildMessage(build(BuildStatus.SUCCEEDED, { message: "pushed" }))).toBeUndefined();
		expect(buildMessage(build(BuildStatus.FAILED))).toBeUndefined();
		expect(buildMessage(build(BuildStatus.QUEUED, { message: "queued", clusterId: "c1" }))).toBeUndefined();
	});

	test("a build of a repository is fetching its source while it awaits the download", () => {
		expect(buildStatusStyle(BuildStatus.AWAITING_UPLOAD, "github").label).toBe("Fetching source");
		expect(buildStatusStyle(BuildStatus.AWAITING_UPLOAD).label).toBe("Awaiting upload");
		expect(emptyBuildLogText(BuildStatus.AWAITING_UPLOAD, "github")).toBe("Downloading the source from GitHub.");
	});

	test("waits for the upload, tails running builds and queries finished ones", () => {
		expect(buildLogSource(build(BuildStatus.AWAITING_UPLOAD))).toEqual({ kind: "none" });
		expect(emptyBuildLogText(BuildStatus.AWAITING_UPLOAD)).toBe("Waiting for the CLI to upload source.");
		expect(buildLogSource(build(BuildStatus.QUEUED))).toEqual({ kind: "tail", sinceMs: CREATED_MS });
		expect(buildLogSource(build(BuildStatus.RUNNING))).toEqual({ kind: "tail", sinceMs: CREATED_MS });
		const finished = CREATED_MS + 2 * MINUTE_MS;
		expect(buildLogSource(build(BuildStatus.FAILED, { finishedAt: msToTimestamp(finished) }))).toEqual({
			kind: "query",
			startMs: CREATED_MS,
			endMs: finished + MINUTE_MS,
		});
	});
});

describe("buildStageNote", () => {
	test("is empty before the build pod starts and once a build succeeds or is canceled", () => {
		expect(buildStageNote(build(BuildStatus.RUNNING))).toBe("");
		expect(buildStageNote(build(BuildStatus.FAILED))).toBe("");
		expect(buildStageNote(build(BuildStatus.SUCCEEDED, { stage: "Push" }))).toBe("");
		expect(buildStageNote(build(BuildStatus.CANCELED, { stage: "Build" }))).toBe("");
	});
});

describe("buildNote", () => {
	test("a running build names its stage and falls back to building", () => {
		expect(buildNote(build(BuildStatus.RUNNING, { stage: "Fetch" }))).toBe("Fetching source");
		expect(buildNote(build(BuildStatus.RUNNING, { stage: "Prepare" }))).toBe("Preparing");
		expect(buildNote(build(BuildStatus.RUNNING, { stage: "Build" }))).toBe("Building the image");
		expect(buildNote(build(BuildStatus.RUNNING, { stage: "Push" }))).toBe("Pushing the image");
		expect(buildNote(build(BuildStatus.RUNNING))).toBe("Building the image");
	});

	test("a build that has not started says what it waits for", () => {
		expect(buildNote(build(BuildStatus.AWAITING_UPLOAD, { sourceType: "github" }))).toBe("Fetching source");
		expect(buildNote(build(BuildStatus.AWAITING_UPLOAD, { sourceType: "cli" }))).toBe("Awaiting upload");
		expect(buildNote(build(BuildStatus.QUEUED, { sourceType: "github" }))).toBe("Queued");
		expect(buildNote(build(BuildStatus.QUEUED, { sourceType: "cli" }))).toBe("Queued");
	});

	test("a build without a cluster says why it waits", () => {
		const waiting = build(BuildStatus.QUEUED, { message: "Waiting for another build to finish" });
		expect(buildNote(waiting)).toBe("Waiting for another build to finish");
		expect(buildStageNote(waiting)).toBe("Waiting for another build to finish");
		expect(buildMessage(waiting)).toBe("Waiting for another build to finish");
	});

	test("an unknown, unspecified or finished build says nothing", () => {
		expect(buildNote(undefined)).toBe("");
		expect(buildNote(build(BuildStatus.UNSPECIFIED))).toBe("");
		expect(buildNote(build(BuildStatus.SUCCEEDED, { stage: "Push" }))).toBe("");
		expect(buildNote(build(BuildStatus.FAILED, { stage: "Build" }))).toBe("");
		expect(buildNote(build(BuildStatus.CANCELED, { stage: "Build" }))).toBe("");
	});
});

describe("buildStarter", () => {
	test("names a member and the client that started the build", () => {
		const starter = buildStarter(
			build(BuildStatus.SUCCEEDED, {
				requestedBy: { type: "user", name: "Ada", email: "ada@example.com", credentialType: "cli_session" },
			}),
		);
		expect(starter).toEqual({ name: "Ada", detail: "CLI" });
	});

	test("labels a token build as an API token", () => {
		const starter = buildStarter(
			build(BuildStatus.SUCCEEDED, {
				requestedBy: { type: "api_token", id: "0199d1c2-0000-7000-8000-00000000a001", credentialType: "api_token" },
			}),
		);
		expect(starter.name).toBe("API token (0000a001)");
	});

	test("names a token build after the token", () => {
		const starter = buildStarter(
			build(BuildStatus.SUCCEEDED, { requestedBy: { type: "api_token", name: "ci", credentialType: "api_token" } }),
		);
		expect(starter).toEqual({ name: "ci", detail: "API token" });
	});
});
