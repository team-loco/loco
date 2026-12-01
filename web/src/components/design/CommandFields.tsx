import type { BuildSource } from "@gen/loco/deployment/v1/deployment_pb";
import { Field } from "./Field";
import { Textarea } from "./Textarea";

type CommandDefaults = Pick<BuildSource, "entrypoint" | "cmd">;

export interface CommandValue {
	command: string;
	args: string;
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
	errors?: Partial<Record<keyof CommandValue, string | null>>;
	disabled?: boolean;
	describedBy?: string | undefined;
	onChange: (patch: Partial<CommandValue>) => void;
}) {
	const commandSet = value.command.trim() !== "";
	const field = (key: keyof CommandValue, label: string, hint: string, placeholder: string) => (
		<Field label={label} hint={hint} error={errors?.[key]}>
			<Textarea
				rows={3}
				value={value[key]}
				placeholder={placeholder}
				className="font-mono placeholder:font-sans placeholder:italic"
				spellCheck={false}
				autoComplete="off"
				disabled={disabled}
				{...(describedBy === undefined ? {} : { "aria-describedby": describedBy })}
				onChange={(e) => {
					onChange({ [key]: e.target.value });
				}}
			/>
		</Field>
	);
	return (
		<div className="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-x-[18px] gap-y-3.5">
			{field(
				"command",
				"Command",
				"One entry per line. Replaces the image ENTRYPOINT; empty keeps it.",
				imageDefault(
					defaults?.entrypoint,
					defaults?.cmd.length ? "None set by the image" : "Uses the image's ENTRYPOINT",
				),
			)}
			{field(
				"args",
				"Arguments",
				commandSet
					? "One entry per line. Passed to the command; empty passes no arguments."
					: "One entry per line. Replaces the image CMD; empty keeps it.",
				commandSet ? "No arguments" : imageDefault(defaults?.cmd, "Uses the image's CMD"),
			)}
		</div>
	);
}

function imageDefault(entries: readonly string[] | undefined, fallback: string) {
	if (entries === undefined || entries.length === 0) return fallback;
	return entries.join("\n");
}
