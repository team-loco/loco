import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { DashboardWidgetSchema, DeploymentsFilter, ErrorStatuses } from "@gen/loco/user/v1/preferences_pb";

/** The default layout the fake API answers with, as the API lays it out. */
export const defaultLayout = [
	{ id: "requests", columns: 3, settings: { case: "requests", value: {} } },
	{ id: "errors", columns: 3, settings: { case: "errors", value: { statuses: ErrorStatuses.SERVER } } },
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
].map((widget) => create(DashboardWidgetSchema, widget as MessageInitShape<typeof DashboardWidgetSchema>));
