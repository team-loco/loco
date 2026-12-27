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
	{ id: "requests", columns: 3, settings: { case: "requests", value: {} } },
	{ id: "errors", columns: 3, settings: { case: "errors", value: { statuses: ErrorStatuses.SERVER } } },
	{ id: "latency", columns: 3, settings: { case: "latency", value: { percentile: LatencyPercentile.P95 } } },
	{ id: "bandwidth-out", columns: 3, settings: { case: "bandwidthOut", value: {} } },
	{ id: "spend", columns: 3, settings: { case: "spend", value: {} } },
	{ id: "allocated", columns: 3, settings: { case: "allocated", value: {} } },
	{ id: "service-map", columns: 7, settings: { case: "serviceMap", value: {} } },
	{ id: "error-events", columns: 5, settings: { case: "errorEvents", value: { rows: 5 } } },
	{
		id: "deployments",
		columns: 12,
		settings: { case: "deployments", value: { filter: DeploymentsFilter.ALL, rows: 10 } },
	},
	{ id: "builds", columns: 6, settings: { case: "builds", value: { rows: 5 } } },
	{ id: "jobs", columns: 6, settings: { case: "jobs", value: {} } },
	{ id: "resource-chart", columns: 6, settings: { case: "resourceChart", value: { metric: ResourceMetric.CPU } } },
	{ id: "logs", columns: 6, settings: { case: "logs", value: {} } },
].map((widget) => create(DashboardWidgetSchema, widget as MessageInitShape<typeof DashboardWidgetSchema>));

const ADDED_BY_HAND = new Set(["latency", "resource-chart", "logs"]);

/** The widgets the fake API's installation has; spend exists only where organizations share it. */
export function widgetDefaults(multiTenant: boolean) {
	return multiTenant ? WIDGETS : WIDGETS.filter((widget) => widget.id !== "spend");
}

export function defaultLayout(multiTenant: boolean) {
	return widgetDefaults(multiTenant).filter((widget) => !ADDED_BY_HAND.has(widget.id));
}
