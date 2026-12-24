import { PlusIcon, XIcon } from "lucide-react";
import { useState, type ReactNode } from "react";

import type { BuildSource } from "@gen/loco/deployment/v1/deployment_pb";
import { Button } from "./Button";
import { Field } from "./Field";
import { withCode } from "./InlineCode";
import { Textarea } from "./Textarea";
import {
	isStartLine,
	pendingText,
	startLineOverride,
	type CommandValue,
	type RailpackStart,
} from "@/lib/start-command";

type CommandDefaults = Pick<BuildSource, "entrypoint" | "cmd">;

const REPLACES_DETECTED = "Runs instead of the command the build detects. Clear the box to use the detected one.";

/** How a container starts: one line for a Railpack image, and the command and arguments of any other. */
export function CommandFields({
	value,
	saved,
	defaults,
	railpack,
	job = false,
	errors,
	disabled = false,
	describedBy,
	onChange,
}: {
	value: CommandValue;
	/** What is saved, which an edit back to the same line restores. */
	saved?: CommandValue | undefined;
	defaults?: CommandDefaults | undefined;
	/** Set when Railpack builds the image. */
	railpack?: RailpackStart | undefined;
	/** Set for a job, whose container is meant to exit. */
	job?: boolean;
	errors?: Partial<Record<keyof CommandValue, ReactNode>>;
	disabled?: boolean;
	describedBy?: string | undefined;
	onChange: (patch: Partial<CommandValue>) => void;
}) {
	if (railpack !== undefined && isStartLine(value)) {
		return (
			<StartLine
				override={value.args[0]}
				saved={saved !== undefined && isStartLine(saved) ? saved.args[0] : undefined}
				start={railpack}
				job={job}
				error={errors?.args ?? errors?.command}
				disabled={disabled}
				describedBy={describedBy}
				onChange={onChange}
			/>
		);
	}
	const commandSet = value.command.length > 0;
	const field = (key: keyof CommandValue, label: string, hint: string, placeholder: string) => (
		<Field label={label} hint={hint} error={errors?.[key]}>
			<EntryList
				label={label}
				entries={value[key]}
				placeholder={placeholder}
				disabled={disabled}
				describedBy={describedBy}
				onChange={(entries) => {
					onChange({ [key]: entries });
				}}
			/>
		</Field>
	);
	const fields = (
		<div className="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-[18px] gap-y-3.5">
			{field(
				"command",
				"Command",
				"One box per entry. Replaces the image ENTRYPOINT; none keeps it.",
				imageDefault(defaults?.entrypoint, "Uses the image's ENTRYPOINT"),
			)}
			{field(
				"args",
				"Arguments",
				commandSet
					? "One box per entry. Passed to the command; none passes no arguments."
					: "One box per entry. Replaces the image CMD; none keeps it.",
				commandSet ? "No arguments" : imageDefault(defaults?.cmd, "Uses the image's CMD"),
			)}
		</div>
	);
	if (railpack === undefined) return fields;
	return (
		<div className="flex flex-col gap-3.5">
			<p className="m-0 text-[12.5px] text-fg3">
				These entries replace the start command the build detects. Remove them to edit it as one line.
			</p>
			{fields}
		</div>
	);
}

/** The one line a Railpack image runs, filled with the detected one until it is replaced. */
function StartLine({
	override,
	saved,
	start,
	job,
	error,
	disabled,
	describedBy,
	onChange,
}: {
	override: string | undefined;
	saved: string | undefined;
	start: RailpackStart;
	job: boolean;
	error: ReactNode;
	disabled: boolean;
	describedBy: string | undefined;
	onChange: (value: CommandValue) => void;
}) {
	// The text while the box has focus, so clearing it does not refill it under the cursor.
	const [typing, setTyping] = useState<string | null>(null);
	const text = typing ?? override ?? (start.state === "detected" ? start.line : "");
	const missing = start.state === "none" && override === undefined;
	return (
		<Field
			label="Start command"
			hint={startHint(override, start, job)}
			error={error ?? (missing ? missingText(job) : undefined)}
		>
			<Textarea
				rows={Math.min(text.split("\n").length, 8)}
				value={text}
				placeholder={start.state === "none" ? undefined : pendingText(start)}
				className="min-h-0 font-mono"
				spellCheck={false}
				autoComplete="off"
				disabled={disabled}
				{...(describedBy === undefined ? {} : { "aria-describedby": describedBy })}
				onChange={(e) => {
					setTyping(e.target.value);
					onChange(startLineOverride(e.target.value, start, saved));
				}}
				onBlur={() => {
					setTyping(null);
				}}
			/>
		</Field>
	);
}

function missingText(job: boolean): string {
	return job
		? "The build detected no start command, so each run does nothing and still counts as succeeded. Enter the command to run."
		: "The build detected no start command, so the container exits at once. Enter the command that starts your app.";
}

function startHint(override: string | undefined, start: RailpackStart, job: boolean): ReactNode {
	const set = override !== undefined;
	switch (start.state) {
		case "detected":
			if (!set) return "Detected by the build. Edit it to run something else.";
			if (override.trim() === start.line.trim())
				return "Set here, so later builds do not change it. Clear the box to use the command each build detects.";
			return withCode`Runs instead of the detected ${start.line}. Clear the box to use the detected one.`;
		case "none":
			return `The build detected no start command, so ${job ? "each run" : "the app"} needs this one.`;
		case "building":
			return set ? REPLACES_DETECTED : "Loco detects it during the build. Enter a command to run that instead.";
		case "unrecorded":
			return set ? REPLACES_DETECTED : "The next build shows the command here. Enter a command to run that instead.";
		case "undecided":
			return (
				<>
					{set ? REPLACES_DETECTED : `${pendingText(start)}. Enter a command to run that instead.`}{" "}
					{withCode`If the folder has a ${"Dockerfile"}, Loco builds with it and passes this line as one argument, without a shell. Set the Dockerfile path of the repository to edit its command and arguments.`}
				</>
			);
	}
}

/** One box per entry, so an entry keeps its newlines and an empty entry keeps its place. */
function EntryList({
	label,
	entries,
	placeholder,
	disabled,
	describedBy,
	onChange,
}: {
	label: string;
	entries: readonly string[];
	placeholder: string;
	disabled: boolean;
	describedBy: string | undefined;
	onChange: (entries: string[]) => void;
}) {
	return (
		<div role="group" aria-label={label} className="flex flex-col gap-1.5">
			{entries.length === 0 && (
				<p className="m-0 font-mono text-[12.5px] whitespace-pre-wrap text-fg3 italic">{placeholder}</p>
			)}
			{entries.map((entry, i) => (
				<div key={i} className="flex items-start gap-1.5">
					<Textarea
						rows={Math.min(entry.split("\n").length, 8)}
						value={entry}
						aria-label={`${label} ${(i + 1).toString()}`}
						className="min-h-0 font-mono"
						spellCheck={false}
						autoComplete="off"
						disabled={disabled}
						{...(describedBy === undefined ? {} : { "aria-describedby": describedBy })}
						onChange={(e) => {
							onChange(entries.map((old, j) => (j === i ? e.target.value : old)));
						}}
					/>
					<Button
						type="button"
						variant="ghost"
						size="icon-sm"
						aria-label={`Remove ${label} ${(i + 1).toString()}`}
						disabled={disabled}
						onClick={() => {
							onChange(entries.filter((_, j) => j !== i));
						}}
					>
						<XIcon />
					</Button>
				</div>
			))}
			<Button
				type="button"
				variant="outline"
				size="sm"
				className="self-start"
				disabled={disabled}
				onClick={() => {
					onChange([...entries, ""]);
				}}
			>
				<PlusIcon />
				Add
			</Button>
		</div>
	);
}

function imageDefault(entries: readonly string[] | undefined, fallback: string) {
	if (entries === undefined || entries.length === 0) return fallback;
	return entries.join("\n");
}
