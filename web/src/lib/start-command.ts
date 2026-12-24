import type { Build } from "@gen/loco/build/v1/build_pb";
import type { Source } from "@gen/loco/github/v1/github_pb";

import { isBuildFinished } from "@/pages/resource/builds";

/** What a service or job sets over its image: `command` replaces the ENTRYPOINT and `args` the CMD. */
export interface CommandValue {
	command: string[];
	args: string[];
}

/** What is known of the one line a Railpack image runs. */
export type RailpackStart =
	| { state: "detected"; line: string }
	/** Railpack found no start command. */
	| { state: "none" }
	/** The build has yet to finish. */
	| { state: "building" }
	/** The build finished without recording a line. */
	| { state: "unrecorded" }
	/** Railpack builds the source unless its folder has a Dockerfile, which only the download shows; `ended` once the build is over without one. */
	| { state: "undecided"; ended: boolean };

/** The start of the image a build makes; undefined when it uses a Dockerfile. */
export function railpackStart(build: Build): RailpackStart | undefined {
	if (build.dockerfilePath !== undefined) return undefined;
	if (build.startCommand === "") return { state: "none" };
	if (build.startCommand !== undefined) return { state: "detected", line: build.startCommand };
	const awaitsDownload = build.gitRepository !== undefined && build.sourceSize === 0n;
	const ended = isBuildFinished(build.status);
	if (awaitsDownload) return { state: "undecided", ended };
	return { state: ended ? "unrecorded" : "building" };
}

/** The start of the image a saved source would build; undefined when it names a Dockerfile. */
export function sourceStart(source: Pick<Source, "dockerfilePath">): RailpackStart | undefined {
	return source.dockerfilePath === undefined ? { state: "undecided", ended: false } : undefined;
}

/** Whether the overrides are a start command line or nothing, so one box can show them. */
export function isStartLine({ command, args }: CommandValue): boolean {
	return command.length === 0 && args.length <= 1 && args[0] !== "";
}

/** The overrides an edited line saves: `saved` when it reads the same, none when it is empty or the detected one. */
export function startLineOverride(line: string, start: RailpackStart, saved?: string): CommandValue {
	const text = line.trim();
	if (text === saved?.trim()) return { command: [], args: [saved] };
	const isDetected = start.state === "detected" && text === start.line.trim();
	return { command: [], args: text === "" || isDetected ? [] : [text] };
}

/** The start command in one line, naming where it comes from when nothing overrides it. */
export function startSummary({ command, args }: CommandValue, start: RailpackStart | undefined, image: string): string {
	const words = [...command, ...args];
	if (words.length > 0) return words.join(" ");
	if (start === undefined) return image;
	if (start.state === "detected") return start.line;
	return start.state === "none" ? "None detected" : pendingText(start);
}

/** What stands in for a line that no build has recorded. */
export function pendingText(start: RailpackStart): string {
	if (start.state === "unrecorded") return "Shown after the next build";
	const ended = start.state === "undecided" && start.ended;
	return ended ? "Detected during the next build" : "Detected during the build";
}
