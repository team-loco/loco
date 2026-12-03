import { isManualJob } from "@/lib/job";
export type SchedulePreset = "manual" | "every" | "hourly" | "daily" | "weekly" | "custom";

/** The pieces a preset schedule is built from; each is the text of one input. */
export interface ScheduleParts {
	preset: SchedulePreset;
	/** Minutes between runs, for "every". */
	every: string;
	/** The minute of the hour, for "hourly". */
	minute: string;
	/** The time of day as HH:MM, for "daily" and "weekly". */
	time: string;
	/** The day of the week, 0 for Sunday, for "weekly". */
	day: string;
}

export const SCHEDULE_PRESETS: { value: SchedulePreset; label: string }[] = [
	{ value: "manual", label: "Manual" },
	{ value: "every", label: "Every few minutes" },
	{ value: "hourly", label: "Hourly" },
	{ value: "daily", label: "Daily" },
	{ value: "weekly", label: "Weekly" },
	{ value: "custom", label: "Custom" },
];

const DEFAULTS: ScheduleParts = { preset: "custom", every: "15", minute: "0", time: "03:00", day: "1" };

const EVERY_RE = /^\*\/(\d+) \* \* \* \*$/;
const HOURLY_RE = /^(\d+) \* \* \* \*$/;
const DAILY_RE = /^(\d+) (\d+) \* \* \*$/;
const WEEKLY_RE = /^(\d+) (\d+) \* \* ([0-6])$/;

const pad = (n: string) => n.padStart(2, "0");

/** The preset an expression is an instance of, with the values it sets; any other expression is custom. */
export function parseSchedule(schedule: string): ScheduleParts {
	const text = schedule.trim();
	if (isManualJob(text)) return { ...DEFAULTS, preset: "manual" };
	const every = EVERY_RE.exec(text);
	if (every !== null) return { ...DEFAULTS, preset: "every", every: every[1] ?? DEFAULTS.every };
	const hourly = HOURLY_RE.exec(text);
	if (hourly !== null) return { ...DEFAULTS, preset: "hourly", minute: hourly[1] ?? DEFAULTS.minute };
	const daily = DAILY_RE.exec(text);
	if (daily !== null) return { ...DEFAULTS, preset: "daily", time: `${pad(daily[2] ?? "0")}:${pad(daily[1] ?? "0")}` };
	const weekly = WEEKLY_RE.exec(text);
	if (weekly !== null)
		return {
			...DEFAULTS,
			preset: "weekly",
			time: `${pad(weekly[2] ?? "0")}:${pad(weekly[1] ?? "0")}`,
			day: weekly[3] ?? DEFAULTS.day,
		};
	return DEFAULTS;
}

/** The expression a preset and its values make; undefined for custom, which has no values of its own. */
export function buildSchedule(parts: ScheduleParts): string | undefined {
	const [hour = "", minute = ""] = parts.time.split(":");
	const at = `${String(Number(minute))} ${String(Number(hour))}`;
	switch (parts.preset) {
		case "manual":
			return "";
		case "every":
			return `*/${parts.every} * * * *`;
		case "hourly":
			return `${parts.minute} * * * *`;
		case "daily":
			return `${at} * * *`;
		case "weekly":
			return `${at} * * ${parts.day}`;
		case "custom":
			return undefined;
	}
}
