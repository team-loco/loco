const MINUTE_MS = 60_000;
const HOUR_MS = 3_600_000;
const MAX_HOURS = 24 * 400;

const MACROS: Record<string, string> = {
	"@yearly": "0 0 1 1 *",
	"@annually": "0 0 1 1 *",
	"@monthly": "0 0 1 * *",
	"@weekly": "0 0 * * 0",
	"@daily": "0 0 * * *",
	"@midnight": "0 0 * * *",
	"@hourly": "0 * * * *",
};

const FIELD_RANGES: readonly [number, number][] = [
	[0, 59],
	[0, 23],
	[1, 31],
	[1, 12],
	[0, 6],
];
const DAY_NAMES = ["sun", "mon", "tue", "wed", "thu", "fri", "sat"];
const MONTH_NAMES = ["jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"];
const PART_RE = /^(\*|\d+(?:-\d+)?)(?:\/(\d+))?$/;

function fieldValues(text: string, [lo, hi]: readonly [number, number]): Set<number> | undefined {
	const out = new Set<number>();
	for (const part of text.split(",")) {
		const m = PART_RE.exec(part);
		const range = m?.[1];
		if (range === undefined) return undefined;
		const step = m?.[2] === undefined ? 1 : Number(m[2]);
		let from = lo;
		let to = hi;
		if (range !== "*") {
			const [a = "", b] = range.split("-");
			from = Number(a);
			to = b === undefined ? (m?.[2] === undefined ? from : hi) : Number(b);
		}
		if (from < lo || to > hi + (hi === 6 ? 1 : 0) || from > to || step < 1) return undefined;
		for (let v = from; v <= to; v += step) out.add(hi === 6 && v === 7 ? 0 : v);
	}
	return out;
}

function named(text: string, names: readonly string[], offset: number): string {
	return text.toLowerCase().replace(/[a-z]{3}/g, (n) => {
		const i = names.indexOf(n);
		return i === -1 ? n : (i + offset).toString();
	});
}

interface Parsed {
	sets: Set<number>[];
	anyDay: boolean;
	anyWeekday: boolean;
}

function parse(schedule: string): Parsed | undefined {
	const text = schedule.trim();
	const fields = (MACROS[text.toLowerCase()] ?? text).split(/\s+/);
	if (fields.length !== 5) return undefined;
	const sets: Set<number>[] = [];
	for (const [i, field] of fields.entries()) {
		const source = i === 3 ? named(field, MONTH_NAMES, 1) : i === 4 ? named(field, DAY_NAMES, 0) : field;
		const range = FIELD_RANGES[i];
		const values = range === undefined ? undefined : fieldValues(source, range);
		if (values === undefined) return undefined;
		sets.push(values);
	}
	return { sets, anyDay: fields[2] === "*", anyWeekday: fields[4] === "*" };
}

const formatters = new Map<string, Intl.DateTimeFormat>();

function localParts(ms: number, timeZone: string) {
	let format = formatters.get(timeZone);
	if (format === undefined) {
		format = new Intl.DateTimeFormat("en-US", {
			timeZone,
			hourCycle: "h23",
			month: "numeric",
			day: "numeric",
			hour: "numeric",
			minute: "numeric",
			weekday: "short",
		});
		formatters.set(timeZone, format);
	}
	const parts = new Map(format.formatToParts(new Date(ms)).map((p) => [p.type, p.value]));
	const part = (type: Intl.DateTimeFormatPartTypes) => parts.get(type) ?? "";
	return {
		minute: Number(part("minute")),
		hour: Number(part("hour")) % 24,
		day: Number(part("day")),
		month: Number(part("month")),
		weekday: DAY_NAMES.indexOf(part("weekday").toLowerCase().slice(0, 3)),
	};
}

/** The next scheduled times after a moment, read in the schedule's time zone; empty when the schedule can't be read. */
export function nextRuns(schedule: string, timeZone: string, afterMs: number, count: number): number[] {
	const parsed = parse(schedule);
	if (parsed === undefined) return [];
	const [minutes, hours, days, months, weekdays] = parsed.sets;
	if (
		minutes === undefined ||
		hours === undefined ||
		days === undefined ||
		months === undefined ||
		weekdays === undefined
	)
		return [];
	const zone = timeZone === "" ? "UTC" : timeZone;
	const minuteList = [...minutes].toSorted((a, b) => a - b);
	const start = Math.floor(afterMs / MINUTE_MS) * MINUTE_MS;
	const out: number[] = [];
	let hourStart = start - localParts(start, zone).minute * MINUTE_MS;
	for (let i = 0; i < MAX_HOURS && out.length < count; i++, hourStart += HOUR_MS) {
		const local = localParts(hourStart, zone);
		const dayMatches =
			parsed.anyDay && parsed.anyWeekday
				? true
				: parsed.anyDay
					? weekdays.has(local.weekday)
					: parsed.anyWeekday
						? days.has(local.day)
						: days.has(local.day) || weekdays.has(local.weekday);
		if (!hours.has(local.hour) || !months.has(local.month) || !dayMatches) continue;
		for (const minute of minuteList) {
			const at = hourStart + minute * MINUTE_MS;
			if (at > afterMs && out.length < count) out.push(at);
		}
	}
	return out;
}
