import { describe, expect, test } from "bun:test";
import { create } from "@bufbuild/protobuf";
import { LogEntrySchema, type LogEntry } from "@gen/loco/observability/v1/observability_pb";

import { logJson, logMessageSource, logMessageText, toRows, visibleLogRows } from "./rows";

const rows = toRows(
	[1, 2, 3].map((seconds) =>
		create(LogEntrySchema, {
			resourceId: "recommendation",
			timestamp: { seconds: BigInt(seconds) },
			body: `record ${String(seconds)}`,
		}),
	),
	new Map(),
);

describe("paused log history", () => {
	test("retains received live rows when disabling the stream clears its buffer", () => {
		const history = rows.slice(0, 1);
		const live = rows.slice(1, 2);
		const snapshot = visibleLogRows(history, live);
		expect(visibleLogRows(history, [], snapshot)).toEqual(snapshot);
		expect(visibleLogRows(history, [], snapshot)).toHaveLength(2);
	});
	test("keeps the paused snapshot stable when history refreshes", () => {
		const snapshot = visibleLogRows(rows.slice(0, 1), rows.slice(1, 2));
		expect(visibleLogRows(rows, [], snapshot)).toEqual(snapshot);
	});
	test("merges refreshed history and a new stream without repeating the overlap", () => {
		const history = rows.slice(0, 2);
		const live = rows.slice(1);
		expect(visibleLogRows(history, live).map((row) => row.entry.body)).toEqual(["record 3", "record 2", "record 1"]);
		expect(history).toEqual(rows.slice(0, 2));
		expect(live).toEqual(rows.slice(1));
	});
	test("preserves separate copies of identical recorded events", () => {
		const entry = create(LogEntrySchema, {
			resourceId: "recommendation",
			body: "repeated",
		});
		const duplicates = toRows([entry, entry], new Map());
		expect(visibleLogRows(duplicates, duplicates)).toHaveLength(2);
	});
	test("merges distinct instrumentation scopes without repeating a history overlap", () => {
		const entry = create(LogEntrySchema, {
			timestamp: { seconds: 1n },
			resourceId: "recommendation",
			body: "request completed",
			scopeName: "application-sdk",
			scopeVersion: "1.0",
		});
		for (const source of [
			{ scopeName: "stdout-collector", scopeVersion: "1.0" },
			{ scopeName: "application-sdk", scopeVersion: "2.0" },
		]) {
			const other = create(LogEntrySchema, { ...entry, ...source });
			const merged = visibleLogRows(toRows([entry], new Map()), toRows([other, entry], new Map()));
			expect(merged.map((row) => [row.entry.scopeName, row.entry.scopeVersion])).toEqual([
				[source.scopeName, source.scopeVersion],
				["application-sdk", "1.0"],
			]);
		}
	});
});

describe("log row identity", () => {
	const line = (requestId: string) =>
		create(LogEntrySchema, {
			timestamp: { seconds: 1n },
			resourceId: "web",
			body: "handled",
			logAttributes: { request_id: requestId },
		});
	test("keeps two lines that differ only in attributes", () => {
		const [a, b] = toRows([line("A"), line("B")], new Map());
		expect(a!.key).not.toBe(b!.key);
	});
	test("shows each request once when history and the live feed overlap in another order", () => {
		const history = toRows([line("A")], new Map());
		const live = toRows([line("B"), line("A")], new Map());
		const ids = visibleLogRows(history, live).map((row) => row.entry.logAttributes["request_id"]);
		expect(ids.toSorted()).toEqual(["A", "B"]);
	});
	test("tells apart lines that differ only in trace id", () => {
		const [a, b] = toRows(
			[
				create(LogEntrySchema, { ...line("A"), traceId: "t1" }),
				create(LogEntrySchema, { ...line("A"), traceId: "t2" }),
			],
			new Map(),
		);
		expect(a!.key).not.toBe(b!.key);
	});
});

describe("copied message", () => {
	const body = '{"order": 9007199254740993, "zero": -0}';
	const [row] = toRows([create(LogEntrySchema, { body })], new Map());
	test("copies the body as written", () => {
		expect(logMessageSource(row!)).toBe(body);
	});
	test("keeps large integers in the shown message and the JSON copy", () => {
		expect(logMessageText(row!)).toContain("9007199254740993");
		expect(logJson(row!, { zone: "utc", clock: "24" })).toContain("9007199254740993");
	});
});

describe("log JSON", () => {
	const utc = { zone: "utc", clock: "24" } as const;
	const parse = (entry: LogEntry) => {
		const [row] = toRows([entry], new Map());
		return JSON.parse(logJson(row!, utc)) as Record<string, unknown>;
	};
	test("writes the timestamp in the preferred zone", () => {
		const json = parse(create(LogEntrySchema, { timestamp: { seconds: 1n }, body: "hello" }));
		expect(json["timestamp"]).toBe("1970-01-01T00:00:01.000Z");
	});
	test("leaves out ids the line does not carry", () => {
		const json = parse(create(LogEntrySchema, { body: "hello" }));
		expect("trace_id" in json).toBe(false);
		expect("span_id" in json).toBe(false);
		expect(parse(create(LogEntrySchema, { body: "x", traceId: "t1", spanId: "s1" }))).toMatchObject({
			trace_id: "t1",
			span_id: "s1",
		});
	});
});
