import { queryLogs } from "@gen/loco/observability/v1/observability-ObservabilityService_connectquery";
import type { DashboardWidget, LogsWidget } from "@gen/loco/user/v1/preferences_pb";

import { ErrorState } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { useOnScreen } from "@/hooks/useOnScreen";
import { observabilityPath } from "@/lib/routes";
import { LogPreview } from "@/pages/observability/LogPreview";
import { withResources } from "@/pages/observability/query";

import { useLogsRead } from "./useLogsRead";
import type { DashboardScope } from "./widgets";
import { GoneResources, WidgetNotes } from "./WidgetNotes";

/** The newest lines of the widget's log query. */
export function LogsCard({
	widget,
	settings,
	scope,
}: {
	widget: DashboardWidget;
	settings: LogsWidget;
	scope: DashboardScope;
}) {
	const { orgId, workspaceId, environmentId, envSlug } = scope;
	const { ref, onScreen } = useOnScreen();
	const { selection, spanMs } = useLogsRead(widget, scope);
	const linkQuery = withResources(
		settings.query,
		selection.resources.map((r) => r.slug),
	);
	const href = observabilityPath(orgId, workspaceId, "logs", { env: envSlug, range: spanMs, q: linkQuery || null });
	return (
		<Section title="Logs" meta={<WidgetNotes widget={widget} scope={scope} selection={selection} spanMs={spanMs} />}>
			<div ref={ref} className="p-2">
				{selection.gone ? (
					<GoneResources />
				) : selection.error !== null ? (
					<ErrorState
						error={selection.error}
						what="logs"
						rpc={queryLogs}
						onRetry={async () => await selection.retry()}
					/>
				) : (
					<LogPreview
						label="Newest log lines"
						workspaceId={workspaceId}
						environmentId={environmentId}
						resourceIds={selection.ids}
						query={settings.query}
						linkQuery={linkQuery}
						at={undefined}
						spanMs={spanMs}
						enabled={selection.ready}
						live={onScreen}
						href={selection.ready ? href : undefined}
						empty="No logs match in this range"
					/>
				)}
			</div>
		</Section>
	);
}
