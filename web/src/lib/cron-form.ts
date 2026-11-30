import type { MessageInitShape } from "@bufbuild/protobuf";
import type { BuildSourceSchema } from "@gen/loco/deployment/v1/deployment_pb";

import { frequencyError, scheduleError } from "@/lib/cron";
import { commandEntries, envVars, type EnvRow } from "@/lib/new-resource";

/** The cron fields a form edits, as typed. */
export interface CronSettings {
	schedule: string;
	timeZone: string;
	regions: string[];
	cpu: string;
	memory: string;
	command: string;
	args: string;
	retries: string;
	timeoutSeconds: string;
}

/** The largest retries and time limit and the shortest interval the installation accepts, from its cron defaults. */
export interface CronLimits {
	maxRetries: number;
	maxTimeoutSeconds: number;
	minIntervalSeconds: number;
}

const DIGITS_RE = /^\d+$/;

function wholeNumberError(text: string, min: number, max: number, label: string): string | null {
	const trimmed = text.trim();
	if (!DIGITS_RE.test(trimmed)) return `Enter a whole number for ${label}.`;
	const n = Number(trimmed);
	return n >= min && n <= max ? null : `${label} is between ${min.toString()} and ${max.toString()}.`;
}

export type CronSettingsErrors = Partial<Record<"schedule" | "regions" | "retries" | "timeoutSeconds", string>>;

export function cronSettingsErrors(settings: CronSettings, limits: CronLimits): CronSettingsErrors {
	const errors: CronSettingsErrors = {};
	const entries: [keyof CronSettingsErrors, string | null][] = [
		["schedule", scheduleError(settings.schedule) ?? frequencyError(settings.schedule, limits.minIntervalSeconds)],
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

/** The fields of a new cron job: its settings, name, image and variables. */
export interface CronCreateForm extends CronSettings {
	name: string;
	image: string;
	vars: EnvRow[];
}

export interface CronSize {
	cpu: string;
	memory: string;
}

/** The size each region runs with: the form's when it was edited or the region has none, else its own. */
export function regionSizes(
	form: CronSettings,
	existing: Readonly<Record<string, CronSize>>,
	sizeEdited: boolean,
): Record<string, CronSize> {
	const chosen = { cpu: form.cpu.trim(), memory: form.memory.trim() };
	return Object.fromEntries(form.regions.map((region) => [region, sizeEdited ? chosen : (existing[region] ?? chosen)]));
}

/** The version a cron deployment records, in the regions `sizes` names. */
export function cronDeploymentSpec(
	form: CronSettings,
	build: MessageInitShape<typeof BuildSourceSchema>,
	env: Record<string, string>,
	sizes: Readonly<Record<string, CronSize>>,
) {
	return {
		build,
		regions: sizes,
		env,
		command: commandEntries(form.command),
		args: commandEntries(form.args),
		schedule: form.schedule.trim(),
		timeZone: form.timeZone.trim(),
		timeoutSeconds: Number(form.timeoutSeconds),
		retries: Number(form.retries),
	};
}

/** What one settings save does: a deploy for container changes, else an update of the configuration. */
export interface SavePlan {
	deploy: boolean;
	update: boolean;
	/** Whether the update carries the cron configuration, not only the name and description. */
	configure: boolean;
}

export function cronSavePlan(changes: {
	metadata: boolean;
	settings: boolean;
	container: boolean;
	regionsRemoved: boolean;
}): SavePlan {
	const configure = changes.container ? changes.regionsRemoved : changes.settings;
	return { deploy: changes.container, update: changes.metadata || configure, configure };
}

/** Applies the variable edits between `base` and `edited` to the variables as they are now. */
export function mergeVars(
	fresh: Readonly<Record<string, string>>,
	base: readonly EnvRow[],
	edited: readonly EnvRow[],
): Record<string, string> {
	const before = Object.fromEntries(envVars([...base]));
	const after = Object.fromEntries(envVars([...edited]));
	const merged = { ...fresh };
	for (const key of Object.keys(before)) if (!(key in after)) delete merged[key];
	for (const [key, value] of Object.entries(after)) if (before[key] !== value) merged[key] = value;
	return merged;
}
