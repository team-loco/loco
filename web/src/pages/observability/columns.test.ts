import { expect, test } from "bun:test";
import { createLoader, createSerializer } from "nuqs";
import { create } from "@bufbuild/protobuf";
import { LogEntrySchema } from "@gen/loco/observability/v1/observability_pb";

import {
	columnLabel,
	columnValue,
	DEFAULT_COLUMNS,
	SYSTEM_COLUMNS,
	columnsParser,
	MIN_COLUMN_WIDTH,
	widthsParser,
} from "./columns";
import { toRows } from "./rows";

const PARSERS = { cols: columnsParser, widths: widthsParser };
const load = createLoader(PARSERS);
const serialize = createSerializer(PARSERS);

test("default columns stay out of the URL and custom ones round-trip", () => {
	expect(serialize({ cols: DEFAULT_COLUMNS })).toBe("");
	expect(load("").cols).toEqual(["level", "resource"]);
	const loadSystem = createLoader({ cols: columnsParser.withDefault(SYSTEM_COLUMNS) });
	expect(loadSystem("").cols).toEqual(["level", "component", "cluster"]);
	const custom = ["level", "replica", "attr:http.method", "source"];
	expect(load(serialize({ cols: custom })).cols).toEqual(custom);
	expect(load("?cols=level,constructor,attr:constructor,attr:").cols).toEqual(["level", "attr:constructor"]);
	const comma = ["level", "attr:a,b"];
	expect(load(serialize({ cols: comma })).cols).toEqual(comma);
});

test("attribute columns read log and resource attributes", () => {
	const entry = create(LogEntrySchema, {
		logAttributes: {
			"http.method": "GET",
			resource: "checkout",
			constructor: "factory",
			method: "custom-method",
		},
		resourceAttributes: { "loco.replica": "7c41e9-x2kd9" },
		scopeName: "application-sdk",
	});
	const row = toRows([entry], new Map())[0];
	if (row === undefined) throw new Error("no row");
	row.resourceName = "api";
	expect(columnValue(row, "attr:http.method")).toBe("GET");
	expect(columnValue(row, "replica")).toBe("7c41e9-x2kd9");
	expect(columnValue(row, "source")).toBe("application-sdk");
	expect(columnValue(row, "attr:missing")).toBe("");
	expect(columnValue(row, "resource")).toBe("api");
	expect(columnValue(row, "attr:resource")).toBe("checkout");
	expect(columnValue(row, "method")).toBe("GET");
	expect(columnValue(row, "attr:method")).toBe("custom-method");
	expect(columnValue(row, "attr:constructor")).toBe("factory");
	expect(columnValue(row, "attr:hasOwnProperty")).toBe("");
	expect(columnLabel("attr:resource")).toBe("resource (attribute)");
	expect(columnLabel("attr:constructor")).toBe("constructor");
});

test("request columns read the common attribute names", () => {
	const entry = create(LogEntrySchema, {
		body: "GET /cart 200",
		logAttributes: { "http.request.method": "GET", "http.route": "/cart", status: "200", duration_ms: "12" },
	});
	const row = toRows([entry], new Map())[0];
	if (row === undefined) throw new Error("no row");
	expect(["method", "path", "status", "duration"].map((c) => columnValue(row, c))).toEqual([
		"GET",
		"/cart",
		"200",
		"12",
	]);
});

test("columns read the fields of a JSON message below the line's own attributes", () => {
	const entry = create(LogEntrySchema, {
		body: '{"http":{"method":"POST"},"path":"/cart","user":{"id":7},"status":500}',
		logAttributes: { status: "200" },
	});
	const row = toRows([entry], new Map())[0];
	if (row === undefined) throw new Error("no row");
	expect(["method", "path", "status", "attr:@user.id"].map((c) => columnValue(row, c))).toEqual([
		"POST",
		"/cart",
		"200",
		"7",
	]);
});

test("column widths round-trip and stay within bounds", () => {
	const widths = { resource: 200, "http.route": 320 };
	expect(load(serialize({ widths })).widths).toEqual(widths);
	expect(load("?widths=level:1,bad,path:x").widths).toEqual({ level: MIN_COLUMN_WIDTH });
	expect(serialize({ widths: {} })).toBe("");
});
