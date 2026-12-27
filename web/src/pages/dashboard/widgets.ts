import type { DashboardWidget } from "@gen/loco/user/v1/preferences_pb";

export type WidgetKind = NonNullable<DashboardWidget["settings"]["case"]>;

export interface WidgetKindInfo {
	name: string;
	description: string;
	/** A stat tile: up to five narrow ones share a row. */
	tile?: true;
	/** Shows the traffic of the range the page header picks. */
	followsRange?: true;
}

/** The kinds this version draws; a layout keeps its other widgets undrawn. */
const WIDGET_KINDS: Partial<Record<WidgetKind, WidgetKindInfo>> = {
	requests: { name: "Requests", description: "Requests to public resources", tile: true, followsRange: true },
	errors: { name: "Errors", description: "5xx responses from public resources", tile: true, followsRange: true },
	bandwidthOut: {
		name: "Bandwidth out",
		description: "Bytes public resources sent to the internet",
		tile: true,
		followsRange: true,
	},
	spend: { name: "Spend", description: "Not available yet", tile: true },
	allocated: { name: "Allocated", description: "CPU and memory reserved in this environment", tile: true },
	serviceMap: { name: "Service map", description: "Resources and which ones read each other’s variables" },
	errorEvents: { name: "Error events", description: "Error events from the last 24 hours" },
	deployments: { name: "Deployments", description: "Rollouts to this environment" },
	builds: { name: "Builds", description: "The newest source builds for this environment" },
	jobs: { name: "Jobs", description: "Scheduled jobs with their last and next run" },
};

export function widgetKind(widget: DashboardWidget): WidgetKindInfo | undefined {
	const kind = widget.settings.case;
	return kind === undefined ? undefined : WIDGET_KINDS[kind];
}

/** Whether the widget shows on this installation; spend exists only on hosted ones. */
export function isDrawn(widget: DashboardWidget, multiTenant: boolean | undefined): boolean {
	if (widget.settings.case === "spend") return multiTenant === true;
	return widgetKind(widget) !== undefined;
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
