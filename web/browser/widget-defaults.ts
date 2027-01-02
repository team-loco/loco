import { create, type MessageInitShape } from "@bufbuild/protobuf";
import {
	DashboardWidgetSchema,
	DeploymentsFilter,
	ErrorStatuses,
	LatencyPercentile,
	ResourceMetric,
} from "@gen/loco/user/v1/preferences_pb";

/** One widget of each kind, in the order and at the sizes the API gives them. */
const WIDGETS = [
	{ id: "requests", x: 0, y: 0, width: 5, height: 5, settings: { case: "requests", value: {} } },
	{
		id: "errors",
		x: 5,
		y: 0,
		width: 5,
		height: 5,
		settings: { case: "errors", value: { statuses: ErrorStatuses.SERVER } },
	},
	{
		id: "latency",
		x: 0,
		y: 0,
		width: 6,
		height: 5,
		settings: { case: "latency", value: { percentile: LatencyPercentile.P95 } },
	},
	{ id: "bandwidth-out", x: 10, y: 0, width: 5, height: 5, settings: { case: "bandwidthOut", value: {} } },
	{ id: "spend", x: 15, y: 0, width: 5, height: 5, settings: { case: "spend", value: {} } },
	{ id: "allocated", x: 20, y: 0, width: 4, height: 5, settings: { case: "allocated", value: {} } },
	{ id: "service-map", x: 0, y: 5, width: 14, height: 9, settings: { case: "serviceMap", value: {} } },
	{ id: "error-events", x: 14, y: 5, width: 10, height: 9, settings: { case: "errorEvents", value: {} } },
	{
		id: "deployments",
		x: 0,
		y: 14,
		width: 24,
		height: 14,
		settings: { case: "deployments", value: { filter: DeploymentsFilter.ALL } },
	},
	{ id: "builds", x: 0, y: 28, width: 12, height: 9, settings: { case: "builds", value: {} } },
	{ id: "jobs", x: 12, y: 28, width: 12, height: 9, settings: { case: "jobs", value: {} } },
	{
		id: "resource-chart",
		x: 0,
		y: 0,
		width: 12,
		height: 9,
		settings: { case: "resourceChart", value: { metric: ResourceMetric.CPU } },
	},
	{ id: "logs", x: 0, y: 0, width: 12, height: 9, settings: { case: "logs", value: {} } },
	{ id: "volumes", x: 0, y: 0, width: 12, height: 9, settings: { case: "volumes", value: {} } },
].map((widget) => create(DashboardWidgetSchema, widget as MessageInitShape<typeof DashboardWidgetSchema>));

const ADDED_BY_HAND = new Set(["latency", "resource-chart", "logs", "volumes"]);

/** The widgets the fake API's installation has; spend exists only where organizations share it. */
export function widgetDefaults(multiTenant: boolean) {
	if (multiTenant) return WIDGETS;
	const tiles = ["requests", "errors", "bandwidth-out", "allocated"];
	return WIDGETS.filter((widget) => widget.id !== "spend").map((widget) => {
		const at = tiles.indexOf(widget.id);
		return at === -1 ? widget : { ...widget, x: at * 6, width: 6 };
	});
}

export function defaultLayout(multiTenant: boolean) {
	return widgetDefaults(multiTenant).filter((widget) => !ADDED_BY_HAND.has(widget.id));
}
