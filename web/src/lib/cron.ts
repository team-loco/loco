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
	if (fields.length !== 5) return text;
	if (month !== "*") return text;
	const everyMinutes = STEP_RE.exec(minute);
	const every = (n: string) => Number(n);
	if (hour === "*" && dom === "*" && dow === "*") {
		if (minute === "*") return "Every minute";
		if (everyMinutes?.[1] !== undefined) return capitalize(plural(every(everyMinutes[1]), "minute"));
		if (NUMBER_RE.test(minute)) return `Every hour at minute ${minute}`;
		return text;
	}
	const everyHours = STEP_RE.exec(hour);
	if (everyHours?.[1] !== undefined && NUMBER_RE.test(minute) && dom === "*" && dow === "*") {
		const base = capitalize(plural(every(everyHours[1]), "hour"));
		return minute === "0" ? base : `${base} at minute ${minute}`;
	}
	const time = clock(hour, minute);
	if (time === undefined) return text;
	if (dom === "*" && dow === "*") return `Every day at ${time}`;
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

/** The IANA zones the browser offers as suggestions; the API decides which it accepts. */
export const TIME_ZONES: readonly string[] = ["UTC", ...Intl.supportedValuesOf("timeZone").filter((z) => z !== "UTC")];

/** A cron job's schedule in words, from its configuration or else a deployment of it; empty when neither has one. */
export function cronSchedule(resource: Resource, environmentId: string, deployment: Deployment | undefined): string {
	const schedule =
		configuredCron(resource, environmentId)?.schedule ??
		(deployment === undefined ? undefined : getCronSpec(deployment)?.schedule);
	return schedule === undefined ? "" : describeSchedule(schedule);
}

/** The note shown whenever a cron job is set to run in more than one region. */
export const MULTI_REGION_NOTE =
	"This job runs once in each region at every scheduled time, so it must be safe to run more than once.";
