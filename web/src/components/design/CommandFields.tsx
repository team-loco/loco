import { PlusIcon, XIcon } from "lucide-react";
import type { ReactNode } from "react";

import type { BuildSource } from "@gen/loco/deployment/v1/deployment_pb";
import { Button } from "./Button";
import { Field } from "./Field";
import { Textarea } from "./Textarea";

type CommandDefaults = Pick<BuildSource, "entrypoint" | "cmd">;

export interface CommandValue {
	command: string[];
	args: string[];
}

export function CommandFields({
	value,
	defaults,
	errors,
	disabled = false,
	describedBy,
	onChange,
}: {
	value: CommandValue;
	defaults?: CommandDefaults | undefined;
	errors?: Partial<Record<keyof CommandValue, ReactNode>>;
	disabled?: boolean;
	describedBy?: string | undefined;
	onChange: (patch: Partial<CommandValue>) => void;
}) {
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
	return (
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
