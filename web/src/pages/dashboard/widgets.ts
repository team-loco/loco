import type { ActivityKind } from "@gen/loco/activity/v1/activity_pb";
import { ResourceType } from "@gen/loco/resource/v1/resource_pb";
import {
	DeploymentsFilter,
	ErrorStatuses,
	LatencyPercentile,
	ResourceMetric,
	type DashboardWidget,
} from "@gen/loco/user/v1/preferences_pb";

import type { Fact } from "@/lib/facts";
import { formatSpan, spanLabel } from "@/lib/obs-time";
import { DAY_MS } from "@/lib/time";

export type WidgetKind = NonNullable<DashboardWidget["settings"]["case"]>;

/** One setting of a kind, by the field of the stored widget it edits. */
export type Setting =
	| {
			control: "resources";
			field: "resourceIds" | "hiddenResourceIds";
			label: string;
			/** What an empty list means. */
			empty: string;
			max: number;
			/** The only type the list offers. */
			type?: ResourceType;
			/** Offers resources of every environment; unset offers the dashboard's. */
			anyEnvironment?: true;
	  }
	| {
			control: "resource";
			field: "resourceId";
			label: string;
			/** What no resource means. */
			empty: string;
			type: ResourceType;
			/** The setting that holds a fact about the resource, emptied when another is picked. */
			clears: "region";
	  }
	| { control: "region"; field: "region"; label: string }
	| { control: "query"; field: "query"; label: string }
	| {
			control: "choice";
			field: "statuses" | "filter" | "includeWarnings" | "failedOnly" | "percentile" | "metric";
			label: string;
			/** A `note` is what the card says while the option is picked. */
			options: readonly { value: number | boolean; label: string; note?: Fact }[];
	  }
	| { control: "rows"; field: "rows"; label: string };

export interface WidgetKindInfo {
	name: string;
	description: string;
	/** A stat tile: up to five narrow ones share a row. */
	tile?: true;
	/** Shows the dashboard's time range, or one of its own. */
	followsRange?: true;
	/** The time before now the widget always shows. */
	fixedSpanMs?: number;
	settings?: readonly Setting[];
}

export const MIN_ROWS = 3;
export const MAX_ROWS = 10;

const PUBLIC_RESOURCES: Setting = {
	control: "resources",
	field: "resourceIds",
	label: "Resources",
	empty: "Every public resource",
	max: 100,
	type: ResourceType.SERVICE,
};
const ANY_RESOURCES: Setting = {
	control: "resources",
	field: "resourceIds",
	label: "Resources",
	empty: "Every resource",
	max: 100,
};
const ROWS: Setting = { control: "rows", field: "rows", label: "Rows shown" };

/** The kinds this version draws; a layout keeps its other widgets undrawn. */
const WIDGET_KINDS: Partial<Record<WidgetKind, WidgetKindInfo>> = {
	requests: {
		name: "Requests",
		description: "Requests to public resources",
		tile: true,
		followsRange: true,
		settings: [PUBLIC_RESOURCES],
	},
	errors: {
		name: "Errors",
		description: "5xx responses from public resources",
		tile: true,
		followsRange: true,
		settings: [
			PUBLIC_RESOURCES,
			{
				control: "choice",
				field: "statuses",
				label: "Responses counted",
				options: [
					{ value: ErrorStatuses.SERVER, label: "5xx" },
					{
						value: ErrorStatuses.CLIENT_AND_SERVER,
						label: "4xx and 5xx",
						note: { label: "Counts", value: "4xx and 5xx" },
					},
				],
			},
		],
	},
	latency: {
		name: "Latency",
		description: "Response time of public resources at one percentile",
		tile: true,
		followsRange: true,
		settings: [
			PUBLIC_RESOURCES,
			{
				control: "choice",
				field: "percentile",
				label: "Percentile",
				options: [
					{ value: LatencyPercentile.P50, label: "p50" },
					{ value: LatencyPercentile.P95, label: "p95" },
					{ value: LatencyPercentile.P99, label: "p99" },
				],
			},
		],
	},
	bandwidthOut: {
		name: "Bandwidth out",
		description: "Bytes public resources sent to the internet",
		tile: true,
		followsRange: true,
		settings: [PUBLIC_RESOURCES],
	},
	spend: { name: "Spend", description: "Not available yet", tile: true },
	allocated: { name: "Allocated", description: "CPU and memory reserved in this environment", tile: true },
	serviceMap: {
		name: "Service map",
		description: "Resources, and the lines between them from traffic or variables",
		settings: [
			{
				control: "resources",
				field: "hiddenResourceIds",
				label: "Hidden resources",
				empty: "Every resource is drawn",
				max: 100,
				// The map draws linked resources of other environments too.
				anyEnvironment: true,
			},
		],
	},
	errorEvents: {
		name: "Error events",
		description: "Error events from the last 24 hours",
		fixedSpanMs: DAY_MS,
		settings: [
			ANY_RESOURCES,
			{
				control: "choice",
				field: "includeWarnings",
				label: "Level",
				options: [
					{ value: false, label: "Errors" },
					{ value: true, label: "Errors and warnings", note: { label: "With", value: "warnings" } },
				],
			},
			ROWS,
		],
	},
	deployments: {
		name: "Activity",
		description: "Deployments, builds and job runs in this environment",
		fixedSpanMs: DAY_MS,
		settings: [
			{
				control: "choice",
				field: "filter",
				label: "Opens on",
				options: [
					{ value: DeploymentsFilter.ALL, label: "All" },
					{ value: DeploymentsFilter.RUNNING, label: "Succeeded" },
					{ value: DeploymentsFilter.IN_PROGRESS, label: "In progress" },
					{ value: DeploymentsFilter.FAILED, label: "Failed" },
				],
			},
			ROWS,
		],
	},
	builds: {
		name: "Builds",
		description: "The newest source builds for this environment",
		settings: [
			ANY_RESOURCES,
			{
				control: "choice",
				field: "failedOnly",
				label: "Builds shown",
				options: [
					{ value: false, label: "All" },
					{ value: true, label: "Failed only", note: { label: "Status", value: "Failed only" } },
				],
			},
			ROWS,
		],
	},
	jobs: {
		name: "Jobs",
		description: "Scheduled jobs with their last and next run",
		settings: [
			{
				control: "resources",
				field: "resourceIds",
				label: "Jobs",
				empty: "Every scheduled job",
				max: 50,
				type: ResourceType.JOB,
			},
		],
	},
	resourceChart: {
		name: "Resource chart",
		description: "One metric of one resource over time",
		followsRange: true,
		settings: [
			{
				control: "resource",
				field: "resourceId",
				label: "Resource",
				empty: "No resource picked",
				type: ResourceType.SERVICE,
				clears: "region",
			},
			{
				control: "choice",
				field: "metric",
				label: "Metric",
				options: [
					{ value: ResourceMetric.CPU, label: "CPU" },
					{ value: ResourceMetric.MEMORY, label: "Memory" },
					{ value: ResourceMetric.REQUESTS, label: "Requests" },
					{ value: ResourceMetric.ERRORS, label: "Errors" },
					{ value: ResourceMetric.LATENCY, label: "Latency" },
				],
			},
			{ control: "region", field: "region", label: "Region" },
		],
	},
	logs: {
		name: "Logs",
		description: "The newest lines of a log query",
		followsRange: true,
		settings: [{ control: "query", field: "query", label: "Query" }, ANY_RESOURCES],
	},
};

export function widgetKind(widget: DashboardWidget): WidgetKindInfo | undefined {
	const kind = widget.settings.case;
	return kind === undefined ? undefined : WIDGET_KINDS[kind];
}

/** The stored value of one setting. */
export function settingValue(widget: DashboardWidget, field: Setting["field"]): unknown {
	return (widget.settings.value as Partial<Record<Setting["field"], unknown>>)[field];
}

/** The widget with one setting changed; whatever else it stores is kept. */
export function withSetting(widget: DashboardWidget, field: Setting["field"], value: unknown): DashboardWidget {
	const settings = { case: widget.settings.case, value: { ...widget.settings.value, [field]: value } };
	return { ...widget, settings: settings as DashboardWidget["settings"] };
}

/** The widget with a value picked for `setting`, and whatever described the value before it emptied. */
export function pickSetting(widget: DashboardWidget, setting: Setting, value: unknown): DashboardWidget {
	const picked = withSetting(widget, setting.field, value);
	const stale = setting.control === "resource" && settingValue(widget, setting.field) !== value;
	return stale ? withSetting(picked, setting.clears, "") : picked;
}

/** The Activity widget showing these kinds; whatever else it stores is kept. */
export function withKinds(widget: DashboardWidget, kinds: readonly ActivityKind[]): DashboardWidget {
	if (widget.settings.case !== "deployments") return widget;
	return { ...widget, settings: { case: "deployments", value: { ...widget.settings.value, kinds: [...kinds] } } };
}

/** The widget showing `seconds` before now; undefined follows the dashboard. */
export function withRange(widget: DashboardWidget, seconds: number | undefined): DashboardWidget {
	const { rangeSeconds: _, ...rest } = widget;
	return seconds === undefined ? rest : { ...rest, rangeSeconds: seconds };
}

/** The resources the widget's settings name, which may include deleted ones. */
export function namedResources(widget: DashboardWidget): readonly string[] {
	const setting = widgetKind(widget)?.settings?.find((s) => s.control === "resources" || s.control === "resource");
	if (setting === undefined) return [];
	const value = settingValue(widget, setting.field) as string | readonly string[];
	if (typeof value !== "string") return value;
	return value === "" ? [] : [value];
}

/** The time a widget that follows the range shows, within what the workspace retains. */
export function widgetSpanMs(widget: DashboardWidget, dashboardMs: number, retentionMs: number | undefined): number {
	if (widget.rangeSeconds === undefined) return dashboardMs;
	return Math.min(widget.rangeSeconds * 1000, retentionMs ?? Infinity);
}

/** The named resources a read found, and how many of them it did not. */
export interface NamedFound {
	names: readonly string[];
	missing: number;
}

/** A span as the range switch writes it: days above one, else the shortest exact unit. */
export function shortSpan(ms: number): string {
	return ms > DAY_MS && ms % DAY_MS === 0 ? `${(ms / DAY_MS).toString()}d` : formatSpan(ms);
}

function resourceNotes(setting: Setting & { control: "resources" }, { names, missing }: NamedFound): Fact[] {
	const value = names.length === 1 ? names[0]! : `${names.length.toString()} resources`;
	if (setting.field === "hiddenResourceIds") return names.length === 0 ? [] : [{ label: "Hidden", value }];
	const gone = `${missing.toString()} ${missing === 1 ? "resource" : "resources"}`;
	return [
		...(names.length === 0 ? [] : [{ label: "Only", value }]),
		...(missing === 0 ? [] : [{ label: "Unavailable", value: gone }]),
	];
}

/**
 * What a card says where it differs from the dashboard: its time range and each setting that narrows or
 * widens what it counts. `dashboardMs` is undefined while the page offers no range.
 */
export function widgetNotes(
	widget: DashboardWidget,
	spanMs: number | undefined,
	dashboardMs: number | undefined,
	found: NamedFound | undefined,
): Fact[] {
	const kind = widgetKind(widget);
	const shownMs = kind?.fixedSpanMs ?? spanMs;
	// A range of the widget's own cannot be read off a header that offers none.
	const compared = dashboardMs !== undefined || widget.rangeSeconds !== undefined;
	const differs = shownMs !== undefined && shownMs !== dashboardMs;
	const notes: Fact[] = compared && differs ? [{ label: "Range", value: spanLabel(shownMs) }] : [];
	for (const setting of kind?.settings ?? []) {
		if (setting.control === "resources" && found !== undefined) notes.push(...resourceNotes(setting, found));
		if (setting.control === "region" || setting.control === "query") {
			const value = settingValue(widget, setting.field) as string;
			if (value !== "") notes.push({ label: setting.label, value });
		}
		if (setting.control !== "choice") continue;
		const note = setting.options.find((o) => o.value === settingValue(widget, setting.field))?.note;
		if (note !== undefined) notes.push(note);
	}
	return notes;
}

/** What every widget of the page reads: the environment it shows and the clock. */
export interface DashboardScope {
	orgId: string;
	workspaceId: string;
	environmentId: string;
	envSlug: string;
	envName: string;
	nowMs: number;
	/** The range the page header picks; unset while no widget follows it. */
	rangeMs?: number | undefined;
	/** The page's first Activity widget, whose picked tab is `deploys` in the address. */
	firstDeploymentsId?: string | undefined;
}

/** The address parameter holding the tab picked on one Activity widget. */
export function deploysParam(widgetId: string, { firstDeploymentsId }: DashboardScope): string {
	return widgetId === firstDeploymentsId ? "deploys" : `deploys-${widgetId}`;
}
