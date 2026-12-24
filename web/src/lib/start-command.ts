/** What a service or job sets over its image: `command` replaces the ENTRYPOINT and `args` the CMD. */
export interface CommandValue {
	command: string[];
	args: string[];
}

/** The start of a Railpack image: its entrypoint is `/bin/bash -c` and its CMD the one line that runs. */
export interface RailpackStart {
	/** The line the build detected; empty when it found none, undefined until a build records it. */
	detected: string | undefined;
}

/** Whether the overrides are a start command line or nothing, so one box can show them. */
export function isStartLine({ command, args }: CommandValue): boolean {
	return command.length === 0 && args.length <= 1 && args[0] !== "";
}

/** The overrides an edited line saves: none when it is empty or the detected one, which a later build may change. */
export function startLineOverride(line: string, detected: string | undefined): CommandValue {
	const text = line.trim();
	return { command: [], args: text === "" || text === detected ? [] : [text] };
}

/** The start command in one line, naming where it comes from when nothing overrides it. */
export function startSummary(
	{ command, args }: CommandValue,
	railpack: RailpackStart | undefined,
	imageDefault: string,
): string {
	const words = [...command, ...args];
	if (words.length > 0) return words.join(" ");
	if (railpack === undefined) return imageDefault;
	if (railpack.detected === "") return "None detected";
	return railpack.detected ?? "Detected during the build";
}
