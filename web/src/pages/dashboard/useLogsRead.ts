import type { DashboardWidget } from "@gen/loco/user/v1/preferences_pb";

import { useTelemetryRetention } from "@/hooks/useTelemetryRetention";

import { useRange } from "./Totals";
import { useSelection } from "./useSelections";
import { namedResources, widgetSpanMs, type DashboardScope } from "./widgets";

/** What a logs widget reads: its chosen resources and how far back, within what logs are retained. */
export function useLogsRead(widget: DashboardWidget, scope: DashboardScope) {
	const selection = useSelection(scope.workspaceId, namedResources(widget));
	const { spanMs: dashboardMs, retentionMs } = useRange(scope);
	const logRetentionMs = useTelemetryRetention("logDays", scope.orgId, scope.workspaceId);
	const shownMs = widgetSpanMs(widget, dashboardMs, retentionMs);
	return { selection, spanMs: Math.min(shownMs, logRetentionMs ?? shownMs) };
}
