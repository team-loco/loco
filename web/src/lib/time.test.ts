import { expect, test } from "bun:test";

import { formatDate, formatDateTime, formatDuration, formatRelative } from "./time";

test("formatRelative gives just now, then minutes, hours and days", () => {
	const now = Date.UTC(2026, 0, 10);
	expect(formatRelative(now - 10_000, now)).toBe("just now");
	expect(formatRelative(now - 5 * 60_000, now)).toBe("5m ago");
	expect(formatRelative(now - 3 * 3_600_000, now)).toBe("3h ago");
	expect(formatRelative(now - 2 * 86_400_000, now)).toBe("2d ago");
	expect(formatRelative(now - 26 * 3_600_000, now)).toBe("1d ago");
	expect(formatRelative(now - 14.9 * 60_000, now)).toBe("14m ago");
	expect(formatRelative(0, now)).toBe("—");
});

test("formatRelative looks ahead", () => {
	expect(formatRelative(10 * 60_000, 0)).toBe("in 10m");
	expect(formatRelative(30_000, 0)).toBe("in under a minute");
	expect(formatRelative(3 * 86_400_000, 0)).toBe("in 3d");
});

test("formatRelative keeps two units when precise", () => {
	const now = 1_000_000_000;
	expect(formatRelative(now + (4 * 60 + 4) * 60_000, now, { precise: true })).toBe("in 4h 4m");
	expect(formatRelative(now + (28 * 60 + 5) * 60_000, now, { precise: true })).toBe("in 1d 4h");
	expect(formatRelative(now - (19 * 60 + 55) * 60_000, now, { precise: true })).toBe("19h 55m ago");
	expect(formatRelative(now + 12 * 60_000, now, { precise: true })).toBe("in 12m");
});

test("formatRelative stays relative at any age", () => {
	const now = Date.UTC(2026, 11, 7);
	expect(formatRelative(now - 29 * 86_400_000, now)).toBe("29d ago");
	expect(formatRelative(now - 45 * 86_400_000, now)).toBe("45d ago");
	expect(formatRelative(now + 40 * 86_400_000, now)).toBe("in 40d");
});

test("formatRelative reads a past event with a slightly future timestamp as just now", () => {
	const now = Date.UTC(2026, 0, 10);
	expect(formatRelative(now + 30_000, now, { past: true })).toBe("just now");
	expect(formatRelative(now, now)).toBe("just now");
	expect(formatRelative(now + 90_000, now, { past: true })).toBe("just now");
});

test("formatRelative keeps a genuine future time under a minute", () => {
	const now = Date.UTC(2026, 0, 10);
	expect(formatRelative(now + 30_000, now)).toBe("in under a minute");
	expect(formatRelative(now + 5 * 60_000, now)).toBe("in 5m");
});

test("formatDate gives the date, or a dash when there is no time", () => {
	const utc = { zone: "utc", clock: "24" } as const;
	expect(formatDate(Date.UTC(2026, 10, 18), utc)).toBe("Nov 18, 2026");
	expect(formatDate(undefined, utc)).toBe("—");
});

test("formatDateTime joins the month, day and clock, with seconds on request", () => {
	const utc = { zone: "utc", clock: "24" } as const;
	const at = Date.UTC(2026, 10, 18, 15, 49, 7, 123);
	expect(formatDateTime(at, false, false, utc)).toBe("Nov 18, 15:49");
	expect(formatDateTime(at, true, false, utc)).toBe("Nov 18, 15:49:07");
	expect(formatDateTime(at, false, true, utc)).toBe("Nov 18, 15:49:07.123");
});

test("formatDuration gives the two largest units", () => {
	for (const [ms, label] of [
		[0, "0s"],
		[10_000, "10s"],
		[59_999, "59s"],
		[60_000, "1m"],
		[185_000, "3m"],
		[5 * 60_000, "5m"],
		[3_720_000, "1h 2m"],
		[3 * 3_600_000, "3h"],
		[(2 * 60 + 5) * 60_000, "2h 5m"],
		[28 * 3_600_000, "1d 4h"],
		[2 * 86_400_000, "2d"],
		[-5, "0s"],
	] as const)
		expect(formatDuration(ms)).toBe(label);
});

test("formatDuration keeps the seconds of a duration under an hour on request", () => {
	expect(formatDuration(185_000, { seconds: true })).toBe("3m 5s");
	expect(formatDuration(108_000, { seconds: true })).toBe("1m 48s");
	expect(formatDuration(120_000, { seconds: true })).toBe("2m");
	expect(formatDuration(3_729_000, { seconds: true })).toBe("1h 2m");
	expect(formatDuration(45_000, { seconds: true })).toBe("45s");
});

import {
	DAY_MS,
	formatStarted,
	formatAxisTime,
	formatClock,
	formatFullTime,
	formatIsoDate,
	formatIsoTimestamp,
	formatMonthYear,
	parseClockInput,
	timeAxis,
	fitTimeTicks,
	timeZoneLabel,
} from "./time";

const utcPref24 = { zone: "utc", clock: "24" } as const;
const utc12 = { zone: "utc", clock: "12" } as const;
const midnight = Date.UTC(2026, 10, 12);

test("formats midnight, noon, milliseconds and the timestamp zone", () => {
	expect(formatClock(midnight, true, utc12)).toBe("12:00:00.000 AM");
	expect(formatClock(midnight + 12 * 3_600_000 + 123, true, utc12)).toBe("12:00:00.123 PM");
	expect(formatFullTime(midnight, false, utc12)).toBe("Nov 12, 2026, 12:00:00 AM UTC");
	expect(formatIsoDate(midnight, utc12)).toBe("2026-11-12");
	expect(formatMonthYear(midnight, utc12)).toBe("Nov 2026");
});

test("places ticks on round boundaries within an unaligned range", () => {
	const from = midnight + 123_000;
	const ticks = timeAxis(from, from + 3_600_000, { zone: "utc", clock: "24" });
	expect(ticks.length).toBeGreaterThanOrEqual(6);
	expect(ticks.length).toBeLessThanOrEqual(9);
	expect(ticks.slice(1, -1).every((t) => t % 300_000 === 0)).toBe(true);
	expect(ticks.every((t) => t >= from && t <= from + 3_600_000)).toBe(true);
	expect(timeAxis(from, from, utc12)).toEqual([]);
});

test("drops a round tick closer to either end than one step", () => {
	const hour = 3_600_000;
	const utc24 = { zone: "utc", clock: "24" } as const;
	const to = midnight + 18 * hour + 8 * 60_000;
	const ticks = timeAxis(to - hour, to, utc24);
	expect(ticks.at(-1)).toBe(to);
	expect(ticks).not.toContain(midnight + 18 * hour);
	expect(ticks.map((t) => formatAxisTime(t, to - hour, to, utc24)).slice(-3)).toEqual(["17:40", "17:50", "18:08"]);
});

test("fits round ticks to the width the labels need", () => {
	const to = Date.UTC(2026, 9, 20, 18, 21);
	const from = to - DAY_MS;
	const wide = fitTimeTicks(from, to, utcPref24, 2000, 6.6);
	expect(wide.map((t) => formatAxisTime(t, from, to, utcPref24))).toEqual([
		"Oct 19 18:21",
		"Oct 20 00:00",
		"03:00",
		"06:00",
		"09:00",
		"12:00",
		"15:00",
		"Oct 20 18:21",
	]);
	expect(fitTimeTicks(from, to, utcPref24, undefined, 6.6)).toEqual(wide);
	const narrow = fitTimeTicks(from, to, utcPref24, 300, 6.6);
	expect(narrow).toEqual(timeAxis(from, to, utcPref24, 2));
	expect(narrow.length).toBeLessThan(wide.length);
});

test("parses clock input without changing midnight and noon", () => {
	expect(parseClockInput("12:00 AM", utc12)).toBe("00:00");
	expect(parseClockInput("12:00 PM", utc12)).toBe("12:00");
	expect(parseClockInput("1:04 pm", utc12)).toBe("13:04");
	for (const value of ["13:00 PM", "0:00 AM", "1:60 PM", "1:00"]) expect(parseClockInput(value, utc12)).toBeNull();
	expect(parseClockInput("23:59", { zone: "utc", clock: "24" })).toBe("23:59");
});

test("daily local ticks stay at midnight through daylight saving changes", () => {
	const from = new Date(2026, 2, 5).getTime();
	const to = new Date(2026, 2, 12).getTime();
	const ticks = timeAxis(from, to, { zone: "local", clock: "24" });
	expect(ticks.length).toBe(8);
	expect(ticks.every((t) => new Date(t).getHours() === 0 && new Date(t).getMinutes() === 0)).toBe(true);
	expect(new Set(ticks.map((t) => formatIsoDate(t, { zone: "local", clock: "24" }))).size).toBe(8);
});

test("local date and clock stay together near a daylight saving boundary", () => {
	const instant = new Date(2026, 2, 8, 3, 4, 5, 123).getTime();
	const pref = { zone: "local", clock: "24" } as const;
	expect(formatClock(instant, true, pref)).toBe("03:04:05.123");
	expect(formatIsoDate(instant, pref)).toBe("2026-03-08");
});

test("daily ticks return to midnight after a midnight clock change", () => {
	const pref = { zone: "local", clock: "24" } as const;
	const ticks = timeAxis(new Date(2026, 8, 3).getTime(), new Date(2026, 8, 10).getTime(), pref);
	expect(ticks.length).toBe(8);
	for (const tick of ticks) {
		const d = new Date(tick);
		expect(tick).toBe(new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime());
	}
});

test("spreads ticks across the requested range, independent of sparse samples", () => {
	const from = new Date(2026, 9, 19, 12).getTime();
	const hour = DAY_MS / 24;
	const ticks = timeAxis(from, from + hour, { zone: "local", clock: "24" });
	expect(ticks).toEqual([from, ...Array.from({ length: 6 }, (_, i) => from + ((i + 1) * hour) / 6)]);
});

test("labels a window that crosses midnight with dates on both ends and at midnight only", () => {
	const from = Date.UTC(2026, 9, 19, 15, 7);
	const to = from + DAY_MS;
	const labels = timeAxis(from, to, utcPref24).map((t) => formatAxisTime(t, from, to, utcPref24));
	expect(labels[0]).toBe("Oct 19 15:07");
	expect(labels.at(-1)).toBe("Oct 20 15:07");
	expect(labels).toContain("Oct 20 00:00");
	expect(labels.slice(1, -1).filter((label) => label !== "Oct 20 00:00")).toSatisfy((rest: string[]) =>
		rest.every((label) => /^\d\d:\d\d$/.test(label)),
	);
});

test("labels a window within one day with clock times", () => {
	const from = Date.UTC(2026, 9, 19, 15, 7);
	const to = from + 3_600_000;
	const labels = timeAxis(from, to, utcPref24).map((t) => formatAxisTime(t, from, to, utcPref24));
	expect(labels.every((label) => /^\d\d:\d\d$/.test(label))).toBe(true);
});

test("labels a 12-hour clock window that crosses midnight", () => {
	const from = Date.UTC(2026, 9, 19, 21, 0);
	expect(formatAxisTime(from + 3 * 3_600_000, from, from + 12 * 3_600_000, utc12)).toBe("Oct 20 12:00 AM");
	expect(formatAxisTime(from + 6 * 3_600_000, from, from + 12 * 3_600_000, utc12)).toBe("3:00 AM");
});

test("labels windows longer than four days with dates", () => {
	const from = Date.UTC(2026, 9, 19, 15, 7);
	expect(formatAxisTime(from + DAY_MS, from, from + 7 * DAY_MS, utcPref24)).toBe("Oct 20");
});

test("a day-long window spaces its inner ticks by one step", () => {
	const from = new Date(2026, 9, 19, 15, 7).getTime();
	const to = from + DAY_MS;
	const ticks = timeAxis(from, to, { zone: "local", clock: "24" }).slice(1, -1);
	const gaps = ticks.slice(1).map((t, i) => t - (ticks[i] ?? 0));
	expect(new Set(gaps).size).toBe(1);
});

test("formats start labels with explicit clock and zone preferences", () => {
	const instant = Date.UTC(2026, 10, 12, 13, 4);
	expect(formatStarted(instant, { zone: "utc", clock: "24" })).toBe("Nov 12, 13:04");
	expect(formatStarted(instant, utc12)).toBe("Nov 12, 1:04 PM");
	const local = new Date(2026, 10, 12, 13, 4).getTime();
	expect(formatStarted(local, { zone: "local", clock: "12" })).toBe("Nov 12, 1:04 PM");
});

test("leaves missing start times blank", () => {
	expect(formatStarted(0, utc12)).toBe("—");
	expect(formatStarted(undefined, utc12)).toBe("—");
});

test("12-hour axes leave room for wider clock labels", () => {
	const to = midnight + 12 * 3_600_000;
	const regular = timeAxis(midnight, to, { zone: "utc", clock: "24" });
	const wide = timeAxis(midnight, to, utc12);
	expect(wide.length).toBeGreaterThanOrEqual(3);
	expect(wide.length).toBeLessThan(regular.length);
	expect(wide).toEqual(Array.from({ length: 5 }, (_, i) => midnight + i * 3 * 3_600_000));
});

test("narrow axes space ticks by the allowed number of steps", () => {
	const from = midnight + 14 * 3_600_000 + 5 * 60_000 + 30_000;
	const to = from + 15 * 60_000;
	const pref = { zone: "utc", clock: "24" } as const;
	expect(timeAxis(from, to, pref).length).toBe(8);
	const narrow = timeAxis(from, to, pref, 3);
	expect(narrow.length).toBeGreaterThanOrEqual(2);
	for (let i = 1; i < narrow.length; i++)
		expect((narrow[i] ?? 0) - (narrow[i - 1] ?? 0)).toBeGreaterThanOrEqual(((to - from) / 3) * 0.75);
});

test("formatIsoTimestamp writes the instant in either zone", () => {
	const ms = Date.UTC(2026, 10, 12, 8, 30, 15, 42);
	expect(formatIsoTimestamp(ms, { zone: "utc", clock: "24" })).toBe("2026-11-12T08:30:15.042Z");
	expect(new Date(formatIsoTimestamp(ms, { zone: "local", clock: "24" })).getTime()).toBe(ms);
});

test("axis ticks start at the range start and end at the range end", () => {
	const pref = { zone: "utc", clock: "12" } as const;
	for (const span of [90_000, 15 * 60_000, 3_600_000, 6 * 3_600_000, DAY_MS, 7 * DAY_MS, 30 * DAY_MS]) {
		const from = midnight + 3 * 3_600_000 + 7 * 60_000 + 13_000;
		const to = from + span;
		const ticks = timeAxis(from, to, pref);
		expect(ticks[0]).toBe(from);
		expect(ticks.at(-1)).toBe(to);
		expect(ticks.length).toBeGreaterThanOrEqual(3);
		expect(ticks).toEqual(ticks.toSorted((a, b) => a - b));
	}
});

test("a time zone of its own writes the time in that zone", () => {
	const pref = { zone: "utc", clock: "24", timeZone: "America/New_York" } as const;
	const ms = Date.UTC(2026, 10, 11, 7, 0, 5, 250);
	expect(formatDateTime(ms, true, false, pref)).toBe("Nov 11, 02:00:05");
	expect(formatIsoTimestamp(ms, pref)).toBe("2026-11-11T02:00:05.250-05:00");
	expect(timeZoneLabel(ms, pref)).toBe("America/New_York");
	expect(formatDateTime(ms, false, false, { zone: "utc", clock: "24" })).toBe("Nov 11, 07:00");
});
