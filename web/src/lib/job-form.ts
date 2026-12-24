import type { MessageInitShape } from "@bufbuild/protobuf";
import type { BuildSourceSchema } from "@gen/loco/deployment/v1/deployment_pb";

import { scheduleError } from "@/lib/job";
import { commandError, envVars, type EnvRow } from "@/lib/new-resource";

/** The job fields a form edits, as typed. */
export interface JobSettings {
	schedule: string;
	timeZone: string;
	regions: string[];
	cpu: string;
	memory: string;
	command: string[];
	args: string[];
	retries: string;
	timeoutSeconds: string;
}

/** The largest retries and time limit the installation accepts, from its job defaults. */
export interface JobLimits {
	maxRetries: number;
	maxTimeoutSeconds: number;
}

const DIGITS_RE = /^\d+$/;

function wholeNumberError(text: string, min: number, max: number, label: string): string | null {
	const trimmed = text.trim();
	if (!DIGITS_RE.test(trimmed)) return `Enter a whole number for ${label}.`;
	const n = Number(trimmed);
	return n >= min && n <= max ? null : `${label} is between ${min.toString()} and ${max.toString()}.`;
}

export type JobSettingsErrors = Partial<
	Record<"schedule" | "regions" | "retries" | "timeoutSeconds" | "command", string>
>;

export function jobSettingsErrors(settings: JobSettings, limits: JobLimits): JobSettingsErrors {
	const errors: JobSettingsErrors = {};
	const entries: [keyof JobSettingsErrors, string | null][] = [
		["schedule", scheduleError(settings.schedule)],
		["command", commandError(settings.command)],
		["regions", settings.regions.length === 0 ? "Choose at least one region." : null],
		["retries", wholeNumberError(settings.retries, 0, limits.maxRetries, "Retries")],
		["timeoutSeconds", wholeNumberError(settings.timeoutSeconds, 1, limits.maxTimeoutSeconds, "Time limit")],
	];
	for (const [key, message] of entries) if (message !== null) errors[key] = message;
	return errors;
}

/** Whether a job placed in these regions runs more than once per scheduled time. */
export function runsInSeveralRegions(regions: readonly string[]): boolean {
	return regions.length > 1;
}

/** The fields of a new job: its settings, name, description, image and variables. */
export interface JobCreateForm extends JobSettings {
	name: string;
	description: string;
	image: string;
	vars: EnvRow[];
}

export interface JobSize {
	cpu: string;
	memory: string;
}

/** The size each region runs with: the form's when it was edited or the region has none, else its own. */
export function regionSizes(
	form: JobSettings,
	existing: Readonly<Record<string, JobSize>>,
	sizeEdited: boolean,
): Record<string, JobSize> {
	const chosen = { cpu: form.cpu.trim(), memory: form.memory.trim() };
	return Object.fromEntries(form.regions.map((region) => [region, sizeEdited ? chosen : (existing[region] ?? chosen)]));
}

/** The version a job deployment records, in the regions `sizes` names. */
export function jobDeploymentSpec(
	form: JobSettings,
	build: MessageInitShape<typeof BuildSourceSchema>,
	env: Record<string, string>,
	sizes: Readonly<Record<string, JobSize>>,
) {
	return {
		build,
		regions: sizes,
		env,
		command: form.command,
		args: form.args,
		schedule: form.schedule.trim(),
		timeZone: form.timeZone.trim(),
		timeoutSeconds: Number(form.timeoutSeconds),
		retries: Number(form.retries),
	};
}

/** Applies the variable edits between `base` and `edited` to the variables as they are now. */
export function mergeVars(
	fresh: Readonly<Record<string, string>>,
	base: readonly EnvRow[],
	edited: readonly EnvRow[],
): Record<string, string> {
	const before = new Map(envVars([...base]));
	const after = new Map(envVars([...edited]));
	const merged = new Map(Object.entries(fresh));
	for (const key of before.keys()) if (!after.has(key)) merged.delete(key);
	for (const [key, value] of after) if (before.get(key) !== value) merged.set(key, value);
	return Object.fromEntries(merged);
}
