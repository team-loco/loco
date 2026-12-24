import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { BuildSchema, BuildStatus } from "@gen/loco/build/v1/build_pb";
import { expect, test } from "bun:test";

import { isStartLine, railpackStart, startLineOverride, startSummary, type RailpackStart } from "./start-command";

const NONE = { command: [], args: [] };
const DETECTED: RailpackStart = { state: "detected", line: "npm start" };

test("a build tells how its image starts once its builder is known", () => {
	const state = (build: MessageInitShape<typeof BuildSchema>) => railpackStart(create(BuildSchema, build))?.state;
	const { AWAITING_UPLOAD, RUNNING, SUCCEEDED, FAILED, CANCELED } = BuildStatus;
	const gitRepository = "acme/web";
	expect(state({ status: SUCCEEDED, dockerfilePath: "Dockerfile" })).toBeUndefined();
	expect(state({ status: SUCCEEDED, startCommand: "npm start" })).toBe("detected");
	expect(state({ status: SUCCEEDED, startCommand: "" })).toBe("none");
	expect(state({ status: AWAITING_UPLOAD, sourceSize: 10n })).toBe("building");
	expect(state({ status: AWAITING_UPLOAD, gitRepository })).toBe("undecided");
	expect(state({ status: FAILED, gitRepository })).toBe("undecided");
	expect(state({ status: RUNNING, gitRepository, sourceSize: 10n })).toBe("building");
	for (const status of [SUCCEEDED, FAILED, CANCELED]) {
		expect(state({ status, gitRepository, sourceSize: 10n })).toBe("unrecorded");
	}
});

test("an empty line and the detected line override nothing", () => {
	expect(startLineOverride("", DETECTED)).toEqual(NONE);
	expect(startLineOverride("  ", { state: "building" })).toEqual(NONE);
	expect(startLineOverride(" npm start ", DETECTED)).toEqual(NONE);
	expect(startLineOverride("npm start", { state: "detected", line: "npm start " })).toEqual(NONE);
	expect(startLineOverride("npm run worker", DETECTED)).toEqual({ command: [], args: ["npm run worker"] });
	expect(startLineOverride("npm start", { state: "building" })).toEqual({ command: [], args: ["npm start"] });
});

test("a line equal to the saved one keeps it, and an empty line removes it", () => {
	expect(startLineOverride("npm start", DETECTED, "npm start")).toEqual({ command: [], args: ["npm start"] });
	expect(startLineOverride("serve", DETECTED, "serve ")).toEqual({ command: [], args: ["serve "] });
	expect(startLineOverride("npm start", DETECTED, "serve")).toEqual(NONE);
	expect(startLineOverride("", DETECTED, "npm start")).toEqual(NONE);
});

test("only a command or several arguments need more than one line", () => {
	expect(isStartLine(NONE)).toBe(true);
	expect(isStartLine({ command: [], args: ["npm start"] })).toBe(true);
	expect(isStartLine({ command: ["/serve"], args: [] })).toBe(false);
	expect(isStartLine({ command: [], args: ["serve", "--port=80"] })).toBe(false);
	expect(isStartLine({ command: [], args: [""] })).toBe(false);
});

test("the summary joins the entries, else names what runs", () => {
	const image = "Image default";
	expect(startSummary({ command: ["/http-echo"], args: ["-text=hi"] }, undefined, image)).toBe("/http-echo -text=hi");
	expect(startSummary(NONE, undefined, image)).toBe(image);
	expect(startSummary(NONE, { state: "undecided", ended: false }, image)).toBe("Detected during the build");
	expect(startSummary(NONE, { state: "undecided", ended: true }, image)).toBe("Detected during the next build");
	expect(startSummary(NONE, { state: "unrecorded" }, image)).toBe("Shown after the next build");
	expect(startSummary(NONE, DETECTED, image)).toBe("npm start");
	expect(startSummary(NONE, { state: "none" }, image)).toBe("None detected");
});
