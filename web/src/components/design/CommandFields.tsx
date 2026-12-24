import { PlusIcon, XIcon } from "lucide-react";
import { useState, type ReactNode } from "react";

import type { BuildSource } from "@gen/loco/deployment/v1/deployment_pb";
import { Button } from "./Button";
import { Field } from "./Field";
import { withCode } from "./InlineCode";
import { Textarea } from "./Textarea";
import { isStartLine, startLineOverride, type CommandValue, type RailpackStart } from "@/lib/start-command";

type CommandDefaults = Pick<BuildSource, "entrypoint" | "cmd">;

/** How a container starts: one line for a Railpack image, and the command and arguments of any other. */
export function CommandFields({
	value,
	defaults,
	railpack,
	errors,
	disabled = false,
	describedBy,
	onChange,
}: {
	value: CommandValue;
	defaults?: CommandDefaults | undefined;
	/** Set when Railpack builds the image. */
	railpack?: RailpackStart | undefined;
	errors?: Partial<Record<keyof CommandValue, ReactNode>>;
	disabled?: boolean;
	describedBy?: string | undefined;
	onChange: (patch: Partial<CommandValue>) => void;
}) {
	if (railpack !== undefined && isStartLine(value)) {
		return (
			<StartLine
				override={value.args[0]}
				detected={railpack.detected}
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
	detected,
	error,
	disabled,
	describedBy,
	onChange,
}: {
	override: string | undefined;
	detected: string | undefined;
	error: ReactNode;
	disabled: boolean;
	describedBy: string | undefined;
	onChange: (value: CommandValue) => void;
}) {
	// The text while the box has focus, so clearing it does not refill it under the cursor.
	const [typing, setTyping] = useState<string | null>(null);
	const text = typing ?? override ?? detected ?? "";
	const missing = detected === "" && override === undefined;
	return (
		<Field
			label="Start command"
			hint={startHint(override, detected)}
			error={
				error ??
				(missing
					? "The build detected no start command, so the container exits at once. Enter the command that starts your app."
					: undefined)
			}
		>
			<Textarea
				rows={Math.min(text.split("\n").length, 8)}
				value={text}
				placeholder={detected === undefined ? "Detected during the build" : undefined}
				className="min-h-0 font-mono"
				spellCheck={false}
				autoComplete="off"
				disabled={disabled}
				{...(describedBy === undefined ? {} : { "aria-describedby": describedBy })}
				onChange={(e) => {
					setTyping(e.target.value);
					onChange(startLineOverride(e.target.value, detected));
				}}
				onBlur={() => {
					setTyping(null);
				}}
			/>
		</Field>
	);
}

function startHint(override: string | undefined, detected: string | undefined): ReactNode {
	if (detected === undefined) {
		return override === undefined
			? "Loco detects it during the build. Enter a command to run that instead."
			: "Runs instead of the command the build detects. Clear the box to use the detected one.";
	}
	if (detected === "") return "The build detected no start command, so the app needs this one.";
	if (override === undefined || override === detected) return "Detected by the build. Edit it to run something else.";
	return withCode`Runs instead of the detected ${detected}. Clear the box to use the detected one.`;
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
