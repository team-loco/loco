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
	const gap = step * 60_000 * 0.75;
	const inner = ticks.filter((t) => t - from >= gap && to - t >= gap);
	const all = [from, ...inner, to];
	return all.length >= 3 ? all : [from, from + (to - from) / 2, to];
}

/** One label format per axis: dates across more than four days, date and time when the window crosses midnight, clock times otherwise. */
export function formatAxisTime(ms: number, from: number, to: number, pref: TimePreferences): string {
	if (to - from > 4 * DAY_MS) return formatMonthDay(ms, pref);
	if (formatIsoDate(from, pref) !== formatIsoDate(to, pref))
		return `${formatMonthDay(ms, pref)} ${formatHourMinute(ms, pref)}`;
	return formatHourMinute(ms, pref);
}

const MINUTE_MS = 60_000;
const RELATIVE_DATE_AFTER_MS = 30 * DAY_MS;

/**
 * A duration as its two largest units: "45s", "3m", "2h 5m", "1d 3h".
 * `seconds` keeps the seconds of a duration between one minute and one hour: "3m 5s".
 */
export function formatDuration(ms: number, { seconds = false }: { seconds?: boolean } = {}): string {
	const total = Math.max(0, Math.floor(ms / 1000));
	if (total < 60) return `${total.toString()}s`;
	const units = [
		["d", Math.floor(total / 86_400)],
		["h", Math.floor((total % 86_400) / 3600)],
		["m", Math.floor((total % 3600) / 60)],
	] as const;
	const lead = units.findIndex(([, value]) => value > 0);
	const [unit, value] = units[lead] ?? ["m", 0];
	const next = lead < 2 ? units[lead + 1] : seconds ? (["s", total % 60] as const) : undefined;
	return next !== undefined && next[1] > 0
		? `${value.toString()}${unit} ${next[1].toString()}${next[0]}`
		: `${value.toString()}${unit}`;
}

interface RelativeOptions {
	/** Keeps two units: "3h 12m ago". */
	precise?: boolean;
	/** The zone of the date shown past 30 days; the browser's zone when omitted. */
	pref?: TimePreferences;
}

const LOCAL_PREFERENCES: TimePreferences = { zone: "local", clock: "24" };

/** A time relative to now: "just now", "5m ago", "3h ago", "2d ago", "in 5m", then the date past 30 days. */
export function formatRelative(ms: number, nowMs: number, { precise = false, pref }: RelativeOptions = {}): string {
	if (ms === 0) return "—";
	const diff = ms - nowMs;
	const away = Math.abs(diff);
	if (away < MINUTE_MS) return diff >= 0 ? "in under a minute" : "just now";
	if (away >= RELATIVE_DATE_AFTER_MS) return formatMonthDayYear(ms, pref ?? LOCAL_PREFERENCES);
	const duration = formatDuration(away);
	const text = precise ? duration : (duration.split(" ")[0] ?? duration);
	return diff >= 0 ? `in ${text}` : `${text} ago`;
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
