import { scheduleError, timeZoneError } from "@/lib/cron";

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

export const MAX_RETRIES = 5;
export const MAX_TIMEOUT_SECONDS = 86_400;

const DIGITS_RE = /^\d+$/;

function wholeNumberError(text: string, min: number, max: number, label: string): string | null {
	const trimmed = text.trim();
	if (!DIGITS_RE.test(trimmed)) return `Enter a whole number for ${label}.`;
	const n = Number(trimmed);
	return n >= min && n <= max ? null : `${label} is between ${min.toString()} and ${max.toString()}.`;
}

export type CronSettingsErrors = Partial<
	Record<"schedule" | "timeZone" | "regions" | "retries" | "timeoutSeconds", string>
>;

export function cronSettingsErrors(settings: CronSettings, zones: readonly string[]): CronSettingsErrors {
	const errors: CronSettingsErrors = {};
	const entries: [keyof CronSettingsErrors, string | null][] = [
		["schedule", scheduleError(settings.schedule)],
		["timeZone", timeZoneError(settings.timeZone, zones)],
		["regions", settings.regions.length === 0 ? "Choose at least one region." : null],
		["retries", wholeNumberError(settings.retries, 0, MAX_RETRIES, "Retries")],
		["timeoutSeconds", wholeNumberError(settings.timeoutSeconds, 1, MAX_TIMEOUT_SECONDS, "Time limit")],
	];
	for (const [key, message] of entries) if (message !== null) errors[key] = message;
	return errors;
}

export function hasCronErrors(errors: CronSettingsErrors): boolean {
	return Object.keys(errors).length > 0;
}

/** Whether a job placed in these regions runs more than once per scheduled time. */
export function runsInSeveralRegions(regions: readonly string[]): boolean {
	return regions.length > 1;
}
