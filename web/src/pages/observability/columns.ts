import { createParser, parseAsArrayOf, parseAsString } from "nuqs";

import { LEVEL_LABEL } from "./format";
import { messagePaths } from "./query";
import { CLUSTER_ATTRIBUTE, type LogRow } from "./rows";

export type ColumnKey = string;
export const ATTRIBUTE_PREFIX = "attr:";

export const SYSTEM_COLUMNS: ColumnKey[] = ["level", "component", "cluster"];
export const PICKABLE_COLUMNS: ColumnKey[] = [
	"level",
	"resource",
	"replica",
	"region",
	"source",
	"method",
	"path",
	"status",
	"duration",
	"trace",
];
export const DEFAULT_COLUMNS: ColumnKey[] = ["level", "resource"];

/** The columns the picker offers: Loco's own telemetry has components and clusters where workspaces have resources. */
export function pickableColumns(installation: boolean): ColumnKey[] {
	return installation
		? PICKABLE_COLUMNS.flatMap((key) => (key === "resource" ? ["component", "cluster"] : [key]))
		: PICKABLE_COLUMNS;
}

const LABELS: Record<string, string> = {
	level: "Level",
	resource: "Resource",
	component: "Component",
	cluster: "Cluster",
	replica: "Replica",
	region: "Region",
	source: "Source",
	trace: "Trace",
	method: "Method",
	path: "Path",
	status: "Status",
	duration: "Duration",
};

// The gateway's access log writes method, path, response_code and duration; the other names come from JSON messages.
const REQUEST_ATTRIBUTES: Record<string, string[]> = {
	method: ["http.request.method", "http.method", "method"],
	path: ["url.path", "http.route", "http.target", "path"],
	status: ["http.response.status_code", "http.status_code", "response_code", "status"],
	duration: ["duration", "duration_ms", "latency"],
};

const WIDTHS: Record<string, number> = {
	level: 88,
	resource: 140,
	component: 140,
	cluster: 140,
	replica: 110,
	region: 112,
	source: 140,
	trace: 128,
	method: 96,
	path: 180,
	status: 84,
	duration: 108,
};
const ATTRIBUTE_WIDTH = 190;
export const MIN_COLUMN_WIDTH = 56;
export const MAX_COLUMN_WIDTH = 640;
const TRACE_PREFIX = 12;

const columnList = parseAsArrayOf(parseAsString);

export const columnsParser = createParser<ColumnKey[]>({
	parse: (raw) => [
		...new Set(
			(columnList.parse(raw) ?? []).filter((key) => {
				const attribute = key.startsWith(ATTRIBUTE_PREFIX) && key.length > ATTRIBUTE_PREFIX.length;
				return Object.hasOwn(LABELS, key) || attribute;
			}),
		),
	],
	serialize: (columns) => columnList.serialize(columns),
	eq: (a, b) => a.join(",") === b.join(","),
}).withDefault(DEFAULT_COLUMNS);

export function columnLabel(key: ColumnKey): string {
	if (!key.startsWith(ATTRIBUTE_PREFIX)) return LABELS[key] ?? key;
	const name = key.slice(ATTRIBUTE_PREFIX.length);
	const sameLabel = [...Object.values(LABELS), "Time", "Message", "Actions"].some(
		(label) => label.toLowerCase() === name.toLowerCase(),
	);
	return sameLabel ? `${name} (attribute)` : name;
}

export type ColumnWidths = Record<ColumnKey, number>;

export function columnWidth(key: ColumnKey, widths: ColumnWidths = {}): number {
	return widths[key] ?? WIDTHS[key] ?? ATTRIBUTE_WIDTH;
}

// The table caps each column at its own maximum; the message column has none.
function clampWidth(width: number): number {
	return Math.round(Math.max(MIN_COLUMN_WIDTH, width));
}

function serializeWidths(widths: ColumnWidths): string {
	return Object.entries(widths)
		.map(([key, width]) => `${key}:${String(width)}`)
		.join(",");
}

/** Widths written as key:px pairs, like "resource:200,path:320". */
export const widthsParser = createParser<ColumnWidths>({
	parse: (raw) => {
		const widths: ColumnWidths = {};
		for (const pair of raw.split(",")) {
			const at = pair.lastIndexOf(":");
			const width = Number(pair.slice(at + 1));
			if (at > 0 && Number.isFinite(width)) widths[pair.slice(0, at)] = clampWidth(width);
		}
		return widths;
	},
	serialize: serializeWidths,
	eq: (a, b) => serializeWidths(a) === serializeWidths(b),
}).withDefault({});

// A column reads the record's own attribute first, then a field of its JSON message, by its @path or by the same dotted name, then a resource attribute.
function rowAttributes(row: LogRow): Record<string, string> {
	const message = messagePaths(row.entry.body);
	return {
		...row.entry.resourceAttributes,
		...Object.fromEntries(message.map(([path, value]) => [path.slice(1), value])),
		...row.entry.logAttributes,
		...Object.fromEntries(message),
	};
}

export function columnValue(row: LogRow, key: ColumnKey): string {
	if (key.startsWith(ATTRIBUTE_PREFIX)) {
		const name = key.slice(ATTRIBUTE_PREFIX.length);
		const attrs = rowAttributes(row);
		return Object.hasOwn(attrs, name) ? attrs[name]! : "";
	}
	switch (key) {
		case "level":
			return LEVEL_LABEL[row.level];
		case "resource":
		case "component":
			return row.resourceName;
		case "cluster":
			return row.entry.resourceAttributes[CLUSTER_ATTRIBUTE] ?? "";
		case "replica":
			return row.replica;
		case "region":
			return row.region;
		case "source":
			return row.entry.scopeName;
		case "trace":
			return row.entry.traceId.slice(0, TRACE_PREFIX);
		default: {
			const attrs = rowAttributes(row);
			const names = REQUEST_ATTRIBUTES[key] ?? [];
			return names.map((name) => attrs[name]).find((v) => v !== undefined && v !== "") ?? "";
		}
	}
}
