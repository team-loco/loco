import type { DashboardWidget } from "@gen/loco/user/v1/preferences_pb";
import { parseAsString, useQueryStates } from "nuqs";

/** The address parameters holding the filters picked on the dashboard's Deployments widgets. */
export function usePickedFilters(widgets: readonly DashboardWidget[]) {
	const keys = [
		"deploys",
		...widgets.filter((widget) => widget.settings.case === "deployments").map((widget) => `deploys-${widget.id}`),
	];
	return useQueryStates(Object.fromEntries(keys.map((key) => [key, parseAsString])), { history: "replace" });
}
