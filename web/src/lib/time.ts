import type { Timestamp } from "@bufbuild/protobuf/wkt";

export { timestampFromMs as msToTimestamp } from "@bufbuild/protobuf/wkt";

export const DAY_MS = 86_400_000;

export function maybeTsMs(ts: Timestamp | undefined): number | undefined {
	if (ts === undefined) return undefined;
	return Number(ts.seconds) * 1000 + Math.floor(ts.nanos / 1_000_000);
}

/** When a deployment became ready; undefined until it does. */
export function readyMs(dep: { startedAt?: Timestamp | undefined }): number | undefined {
	return maybeTsMs(dep.startedAt);
}

export function tsMs(ts: Timestamp | undefined): number {
	return maybeTsMs(ts) ?? 0;
}

export function pad(n: number, width = 2): string {
	return n.toString().padStart(width, "0");
}

export interface TimePreferences {
	zone: "local" | "utc";
	clock: "24" | "12";
	/** An IANA zone that replaces `zone`, for a page whose times belong to one place. */
	timeZone?: string | undefined;
}

const zonePartFormats = new Map<string, Intl.DateTimeFormat>();

/** The wall-clock parts of an instant in an IANA zone. */
function zoneParts(ms: number, timeZone: string) {
	let format = zonePartFormats.get(timeZone);
	if (format === undefined) {
		format = new Intl.DateTimeFormat("en-US", {
			timeZone,
			hourCycle: "h23",
			year: "numeric",
			month: "numeric",
			day: "numeric",
			hour: "numeric",
			minute: "numeric",
			second: "numeric",
		});
		zonePartFormats.set(timeZone, format);
	}
	const value = (type: string) => Number(format.formatToParts(ms).find((p) => p.type === type)?.value ?? 0);
	return {
		year: value("year"),
		month: value("month") - 1,
		day: value("day"),
		hour: value("hour"),
		minute: value("minute"),
		second: value("second"),
		ms: ((ms % 1000) + 1000) % 1000,
	};
}

function parts(ms: number, pref: TimePreferences) {
	if (pref.timeZone !== undefined) return zoneParts(ms, pref.timeZone);
	const instant = new Date(ms);
	const d = pref.zone === "utc" ? instant : new Date(ms - instant.getTimezoneOffset() * 60_000);
	return {
		year: d.getUTCFullYear(),
		month: d.getUTCMonth(),
		day: d.getUTCDate(),
		hour: d.getUTCHours(),
		minute: d.getUTCMinutes(),
		second: d.getUTCSeconds(),
		ms: d.getUTCMilliseconds(),
	};
}

function clock(ms: number, seconds: boolean, withMs: boolean, pref: TimePreferences): string {
	const p = parts(ms, pref);
	const h12 = pref.clock === "12";
	const hour = h12 ? String(p.hour % 12 || 12) : pad(p.hour);
	return `${hour}:${pad(p.minute)}${seconds ? `:${pad(p.second)}` : ""}${withMs ? `.${pad(p.ms, 3)}` : ""}${h12 ? (p.hour < 12 ? " AM" : " PM") : ""}`;
}

export function formatHourMinute(ms: number, pref: TimePreferences): string {
	return clock(ms, false, false, pref);
}

export function formatClock(ms: number, withMs: boolean, pref: TimePreferences): string {
	return clock(ms, true, withMs, pref);
}

/** An ISO 8601 timestamp with milliseconds, written in the preferred zone. */
export function formatIsoTimestamp(ms: number, pref: TimePreferences): string {
	const p = parts(ms, pref);
	const offset =
		pref.timeZone !== undefined
			? Math.round(
					(Date.UTC(p.year, p.month, p.day, p.hour, p.minute, p.second) - Math.floor(ms / 1000) * 1000) / 60_000,
				)
			: pref.zone === "utc"
				? 0
				: -new Date(ms).getTimezoneOffset();
	const sign = offset < 0 ? "-" : "+";
	const zone = offset === 0 ? "Z" : `${sign}${pad(Math.floor(Math.abs(offset) / 60))}:${pad(Math.abs(offset) % 60)}`;
	return `${formatIsoDate(ms, pref)}T${pad(p.hour)}:${pad(p.minute)}:${pad(p.second)}.${pad(p.ms, 3)}${zone}`;
}

export function formatIsoDate(ms: number, pref: TimePreferences): string {
	const p = parts(ms, pref);
	return `${String(p.year)}-${pad(p.month + 1)}-${pad(p.day)}`;
}

function createDateFormats(timeZone: string) {
	return {
		monthDay: new Intl.DateTimeFormat("en-US", { timeZone, month: "short", day: "numeric" }),
		monthDayYear: new Intl.DateTimeFormat("en-US", { timeZone, month: "short", day: "numeric", year: "numeric" }),
		monthYear: new Intl.DateTimeFormat("en-US", { timeZone, month: "short", year: "numeric" }),
		weekdayDate: new Intl.DateTimeFormat("en-US", { timeZone, weekday: "short", month: "short", day: "numeric" }),
	};
}

const localZoneFormat = new Intl.DateTimeFormat("en-US", { timeZoneName: "short" });
const localZone = localZoneFormat.resolvedOptions().timeZone;
const dateFormats = { local: createDateFormats(localZone), utc: createDateFormats("UTC") };
const zoneDateFormats = new Map<string, ReturnType<typeof createDateFormats>>();

function formatsFor(pref: TimePreferences) {
	if (pref.timeZone === undefined) return dateFormats[pref.zone];
	let formats = zoneDateFormats.get(pref.timeZone);
	if (formats === undefined) {
		formats = createDateFormats(pref.timeZone);
		zoneDateFormats.set(pref.timeZone, formats);
	}
	return formats;
}

export function formatMonthDay(ms: number, pref: TimePreferences): string {
	return formatsFor(pref).monthDay.format(ms);
}

/** The absolute time shown in lists and tooltips: "Nov 18, 15:49", with seconds or milliseconds when asked. */
export function formatDateTime(ms: number, withSeconds: boolean, withMs: boolean, pref: TimePreferences): string {
	return `${formatMonthDay(ms, pref)}, ${clock(ms, withSeconds || withMs, withMs, pref)}`;
}

export function formatStarted(ms: number | undefined, pref: TimePreferences): string {
	return ms === undefined || ms === 0 ? "—" : formatDateTime(ms, false, false, pref);
}

export function formatMonthDayYear(ms: number, pref: TimePreferences): string {
	return formatsFor(pref).monthDayYear.format(ms);
}

/** A date such as "Nov 18, 2026"; "—" when there is no time. */
export function formatDate(ms: number | undefined, pref: TimePreferences): string {
	return ms === undefined || ms === 0 ? "—" : formatMonthDayYear(ms, pref);
}

export function formatMonthYear(ms: number, pref: TimePreferences): string {
	return formatsFor(pref).monthYear.format(ms);
}

export function timeZoneLabel(ms: number, pref: TimePreferences): string {
	if (pref.timeZone !== undefined) return pref.timeZone;
	if (pref.zone === "utc") return "UTC";
	return localZoneFormat.formatToParts(ms).find((p) => p.type === "timeZoneName")?.value ?? localZone;
}

export function formatFullTime(ms: number, withMs: boolean, pref: TimePreferences): string {
	return `${formatMonthDayYear(ms, pref)}, ${formatClock(ms, withMs, pref)} ${timeZoneLabel(ms, pref)}`;
}

const TWELVE_HOUR_TICK_TARGET = 5;
const MIN_FIT_STEPS = 2;
const AXIS_MINUTES = [1, 2, 5, 10, 15, 30, 60, 120, 180, 360, 720, 1440, 2880, 10080];

/** Tick times across [from, to]: both ends plus round times between, at most `maxSteps` intervals apart end to end. */
export function timeAxis(from: number, to: number, pref: TimePreferences, maxSteps = Infinity): number[] {
	if (!Number.isFinite(from) || !Number.isFinite(to) || to <= from) return [];
	const target = Math.min(pref.clock === "12" ? TWELVE_HOUR_TICK_TARGET : 8, maxSteps);
	const step = AXIS_MINUTES.find((m) => (to - from) / (m * 60_000) <= target) ?? 10080;
	const ticks: number[] = [];
	if (step < 1440) {
		for (let t = Math.ceil(from / 60_000) * 60_000; t <= to; t += 60_000) {
			const p = parts(t, pref);
			if ((p.hour * 60 + p.minute) % step === 0) ticks.push(t);
		}
	} else {
		const p = parts(from, pref);
		const days = step / 1440;
		const day = Math.ceil(Date.UTC(p.year, p.month, p.day) / (DAY_MS * days)) * days;
		const d = new Date(day * DAY_MS);
		const local = pref.zone === "utc" ? d : new Date(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate());
		while (local.getTime() <= to) {
			if (local.getTime() >= from) ticks.push(local.getTime());
			if (pref.zone === "utc") local.setUTCDate(local.getUTCDate() + days);
			else {
				local.setDate(local.getDate() + days);
				local.setHours(0, 0, 0, 0);
			}
		}
	}
	const gap = step * 60_000;
	const inner = ticks.filter((t) => t - from >= gap && to - t >= gap);
	const all = [from, ...inner, to];
	return all.length >= 3 ? all : [from, from + (to - from) / 2, to];
}

/** Tick times that leave room for their labels in a plot `widthPx` wide, as many as fit up to the usual eight intervals. */
export function fitTimeAxis(
	from: number,
	to: number,
	pref: TimePreferences,
	widthPx: number,
	charPx: number,
	gapPx: number,
): number[] {
	// Labels centre on their tick, except the first and last, which sit inside the plot's edges.
	const crowded = (ticks: number[]) =>
		ticks.slice(1).some((t, i) => {
			const [before, after] = [ticks[i]!, t].map((tick) => formatAxisTime(tick, from, to, pref).length * charPx);
			const reach = (i === 0 ? before! : before! / 2) + (i === ticks.length - 2 ? after! : after! / 2);
			return ((t - ticks[i]!) / (to - from)) * widthPx < reach + gapPx;
		});
	let ticks = timeAxis(from, to, pref);
	for (let steps = 8; steps > MIN_FIT_STEPS && ticks.length > 2 && crowded(ticks); steps--)
		ticks = timeAxis(from, to, pref, steps - 1);
	return ticks;
}

/**
 * One label format per axis: dates across more than four days, clock times within one day. Across midnight,
 * the two ends and the midnight tick carry the date, so every other tick stays short enough to fit.
 */
export function formatAxisTime(ms: number, from: number, to: number, pref: TimePreferences): string {
	if (to - from > 4 * DAY_MS) return formatMonthDay(ms, pref);
	if (formatIsoDate(from, pref) !== formatIsoDate(to, pref)) {
		const p = parts(ms, pref);
		const startsDay = p.hour === 0 && p.minute === 0;
		if (ms === from || ms === to || startsDay) return `${formatMonthDay(ms, pref)} ${formatHourMinute(ms, pref)}`;
	}
	return formatHourMinute(ms, pref);
}

const MINUTE_MS = 60_000;

function suffix(value: number, unit: string): string {
	return value > 0 ? ` ${value.toString()}${unit}` : "";
}

/**
 * A duration as its two largest units: "45s", "3m", "2h 5m", "1d 3h".
 * `seconds` keeps the seconds of a duration between one minute and one hour: "3m 5s".
 */
export function formatDuration(ms: number, { seconds = false }: { seconds?: boolean } = {}): string {
	const totalSeconds = Math.max(0, Math.floor(ms / 1000));
	const totalMinutes = Math.floor(totalSeconds / 60);
	const totalHours = Math.floor(totalMinutes / 60);

	if (totalHours >= 24) return `${Math.floor(totalHours / 24).toString()}d${suffix(totalHours % 24, "h")}`;
	if (totalHours >= 1) return `${totalHours.toString()}h${suffix(totalMinutes % 60, "m")}`;
	if (totalMinutes >= 1) return `${totalMinutes.toString()}m${seconds ? suffix(totalSeconds % 60, "s") : ""}`;
	return `${totalSeconds.toString()}s`;
}

interface RelativeOptions {
	/** Keeps two units: "3h 12m ago". */
	precise?: boolean;
	/** The time is something that already happened, so a time slightly ahead of now (clock skew) reads as just now. */
	past?: boolean;
}

/** A time relative to now: "just now", "5m ago", "3h ago", "2d ago", "in under a minute", "in 5m". */
export function formatRelative(
	ms: number,
	nowMs: number,
	{ precise = false, past = false }: RelativeOptions = {},
): string {
	if (ms === 0) return "—";
	const diff = past ? Math.min(ms - nowMs, 0) : ms - nowMs;
	if (Math.abs(diff) < MINUTE_MS) return diff > 0 ? "in under a minute" : "just now";
	const duration = formatDuration(Math.abs(diff));
	const text = precise ? duration : (duration.split(" ")[0] ?? duration);
	return diff > 0 ? `in ${text}` : `${text} ago`;
}

export function parseClockInput(value: string, pref: TimePreferences): string | null {
	const match = /^(\d{1,2}):(\d{2})(?:\s*(AM|PM))?$/i.exec(value.trim());
	if (match === null) return null;
	let hour = Number(match[1]);
	const minute = Number(match[2]);
	if (minute > 59) return null;
	if (pref.clock === "12") {
		if (hour < 1 || hour > 12 || match[3] === undefined) return null;
		hour = (hour % 12) + (match[3].toUpperCase() === "PM" ? 12 : 0);
	} else if (hour > 23 || match[3] !== undefined) return null;
	return `${pad(hour)}:${pad(minute)}`;
}

export function formatWeekdayDate(ms: number, pref: TimePreferences): string {
	return formatsFor(pref).weekdayDate.format(ms);
}

export function previousDay(ms: number, pref: TimePreferences): number {
	const d = new Date(ms);
	if (pref.zone === "utc") d.setUTCDate(d.getUTCDate() - 1);
	else d.setDate(d.getDate() - 1);
	return d.getTime();
}
