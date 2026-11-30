import type { Deployment } from "@gen/loco/deployment/v1/deployment_pb";
import type { CronSpec, Resource } from "@gen/loco/resource/v1/resource_pb";

import { getCronSpec } from "@/lib/deployment-utils";
import { resourceConfiguration } from "@/lib/resource-regions";

/** The cron configuration of a resource in an environment. */
export function configuredCron(resource: Resource, environmentId: string): CronSpec | undefined {
	const spec = resourceConfiguration(resource, environmentId)?.spec?.spec;
	return spec?.case === "cron" ? spec.value : undefined;
}

const MACROS: Record<string, string> = {
	"@yearly": "Every year on January 1 at 00:00",
	"@annually": "Every year on January 1 at 00:00",
	"@monthly": "On the 1st of every month at 00:00",
	"@weekly": "Every Sunday at 00:00",
	"@daily": "Every day at 00:00",
	"@midnight": "Every day at 00:00",
	"@hourly": "Every hour on the hour",
};

const WEEKDAYS = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];
const DAY_ALIASES = ["sun", "mon", "tue", "wed", "thu", "fri", "sat"];
const NUMBER_RE = /^\d+$/;
const STEP_RE = /^(?:\*|0)\/(\d+)$/;

function plural(n: number, unit: string): string {
	return n === 1 ? `every ${unit}` : `every ${n.toString()} ${unit}s`;
}

function capitalize(text: string): string {
	return text.charAt(0).toUpperCase() + text.slice(1);
}

function clock(hour: string, minute: string): string | undefined {
	if (!NUMBER_RE.test(hour) || !NUMBER_RE.test(minute)) return undefined;
	return `${hour.padStart(2, "0")}:${minute.padStart(2, "0")}`;
}

function weekday(token: string): number | undefined {
	const lower = token.toLowerCase();
	const named = DAY_ALIASES.indexOf(lower);
	if (named !== -1) return named;
	if (!NUMBER_RE.test(token)) return undefined;
	const n = Number(token);
	return n >= 0 && n <= 7 ? n % 7 : undefined;
}

function weekdays(field: string): string | undefined {
	if (field === "1-5" || field.toLowerCase() === "mon-fri") return "weekday";
	const days = field.split(",").map(weekday);
	if (days.length === 0 || days.some((d) => d === undefined)) return undefined;
	const names = days.map((d) => WEEKDAYS[d ?? 0] ?? "");
	return names.length === 1 ? names[0] : `${names.slice(0, -1).join(", ")} and ${names.at(-1) ?? ""}`;
}

/** A schedule in words; an expression with no plain reading comes back as written. */
export function describeSchedule(schedule: string): string {
	const text = schedule.trim();
	const macro = MACROS[text.toLowerCase()];
	if (macro !== undefined) return macro;
	const fields = text.split(/\s+/);
	const [minute = "", hour = "", dom = "", month = "", dow = ""] = fields;
	if (fields.length !== 5 || month !== "*") return text;
	const everyDay = dom === "*" && dow === "*";
	const minuteStep = STEP_RE.exec(minute)?.[1];
	const hourStep = STEP_RE.exec(hour)?.[1];
	const stepsHours = hourStep !== undefined && NUMBER_RE.test(minute);
	if (hour === "*" && everyDay) {
		if (minute === "*") return "Every minute";
		if (minuteStep !== undefined) return capitalize(plural(Number(minuteStep), "minute"));
		return NUMBER_RE.test(minute) ? `Every hour at minute ${minute}` : text;
	}
	if (stepsHours && everyDay) {
		const base = capitalize(plural(Number(hourStep), "hour"));
		return minute === "0" ? base : `${base} at minute ${minute}`;
	}
	const time = clock(hour, minute);
	if (time === undefined) return text;
	if (everyDay) return `Every day at ${time}`;
	if (dom === "*") {
		const days = weekdays(dow);
		if (days === undefined) return text;
		return days === "weekday" ? `Every weekday at ${time}` : `Every ${days} at ${time}`;
	}
	if (dow === "*" && NUMBER_RE.test(dom)) return `On day ${dom} of every month at ${time}`;
	return text;
}

const SCHEDULE_HINT = "Use five fields, such as 0 3 * * *, or a macro such as @daily.";

/** A shape check the API repeats with the full parser; null when the text could be a schedule. */
export function scheduleError(schedule: string): string | null {
	const text = schedule.trim();
	if (text === "") return "Enter a schedule.";
	if (text.startsWith("@")) return text.toLowerCase() in MACROS ? null : SCHEDULE_HINT;
	return text.split(/\s+/).length === 5 ? null : SCHEDULE_HINT;
}

const FIELD_PART_RE = /^(\*|\d+)(?:-(\d+))?(?:\/(\d+))?$/;

/** The values a minute or hour field selects up to `max`; undefined for syntax this reader skips. */
function fieldValues(field: string, max: number): number[] | undefined {
	const values = new Set<number>();
	for (const part of field.split(",")) {
		const match = FIELD_PART_RE.exec(part);
		if (match === null) return undefined;
		const [, start = "", end, step] = match;
		const from = start === "*" ? 0 : Number(start);
		const to = end !== undefined ? Number(end) : start === "*" || step !== undefined ? max : from;
		const by = step === undefined ? 1 : Number(step);
		const unreadable = by < 1 || from > to || to > max;
		if (unreadable) return undefined;
		for (let value = from; value <= to; value += by) values.add(value);
	}
	return [...values].toSorted((a, b) => a - b);
}

/**
 * The shortest gap in minutes the minute and hour fields put between two runs on one day; null when
 * they leave one run a day or use syntax this reader skips, such as a macro. The API checks every day.
 */
export function shortestGapMinutes(schedule: string): number | null {
	const [minute = "", hour = ""] = schedule.trim().split(/\s+/);
	const minutes = fieldValues(minute, 59);
	const hours = fieldValues(hour, 23);
	if (minutes === undefined || hours === undefined) return null;
	const gaps = minutes.slice(1).map((m, i) => m - (minutes[i] ?? 0));
	if (hours.some((h) => hours.includes(h + 1))) gaps.push(60 - (minutes.at(-1) ?? 0) + (minutes[0] ?? 0));
	return gaps.length === 0 ? null : Math.min(...gaps);
}

/** An error when the schedule runs more often than the installation's minimum interval, a whole number of minutes. */
export function frequencyError(schedule: string, minIntervalSeconds: number): string | null {
	const minimum = Math.ceil(minIntervalSeconds / 60);
	const gap = shortestGapMinutes(schedule);
	if (gap === null || gap >= minimum) return null;
	return `Scheduled times must be at least ${minimum.toString()} ${minimum === 1 ? "minute" : "minutes"} apart.`;
}

/** The IANA zones the browser offers as suggestions; the API decides which it accepts. */
export const TIME_ZONES: readonly string[] = ["UTC", ...Intl.supportedValuesOf("timeZone").filter((z) => z !== "UTC")];

/** A cron job's schedule in words, from the deployment that runs it or else its configuration; empty when neither has one. */
export function cronSchedule(resource: Resource, environmentId: string, deployment: Deployment | undefined): string {
	const schedule =
		(deployment === undefined ? undefined : getCronSpec(deployment)?.schedule) ??
		configuredCron(resource, environmentId)?.schedule;
	return schedule === undefined ? "" : describeSchedule(schedule);
}

/** The note shown whenever a cron job is set to run in more than one region. */
export const MULTI_REGION_NOTE =
	"This job runs once in each region at every scheduled time, so it must be safe to run more than once.";
