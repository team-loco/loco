export type WidgetType =
	| "requests"
	| "errors"
	| "bandwidth"
	| "spend"
	| "allocated"
	| "serviceMap"
	| "errorEvents"
	| "deployments"
	| "builds"
	| "jobs";

export interface Widget {
	type: WidgetType;
}

export type WidgetSize = "quarter" | "half" | "full";

export const WIDGET_SIZE: Record<WidgetType, WidgetSize> = {
	requests: "quarter",
	errors: "quarter",
	bandwidth: "quarter",
	spend: "quarter",
	allocated: "quarter",
	serviceMap: "half",
	errorEvents: "half",
	deployments: "full",
	builds: "half",
	jobs: "half",
};

export const DEFAULT_WIDGETS: Widget[] = [
	{ type: "requests" },
	{ type: "errors" },
	{ type: "bandwidth" },
	{ type: "spend" },
	{ type: "allocated" },
	{ type: "serviceMap" },
	{ type: "errorEvents" },
	{ type: "deployments" },
	{ type: "builds" },
	{ type: "jobs" },
];

/** Splits the widgets, in order, into runs of one size; each run lays out together. */
export function widgetRuns(widgets: readonly Widget[]): { size: WidgetSize; widgets: Widget[] }[] {
	const runs: { size: WidgetSize; widgets: Widget[] }[] = [];
	for (const widget of widgets) {
		const size = WIDGET_SIZE[widget.type];
		const run = runs.at(-1);
		if (run?.size === size) run.widgets.push(widget);
		else runs.push({ size, widgets: [widget] });
	}
	return runs;
}

/** What every widget of the page reads: the environment it shows and the clock. */
export interface DashboardScope {
	orgId: string;
	workspaceId: string;
	environmentId: string;
	envSlug: string;
	envName: string;
	nowMs: number;
}
