import type { DashboardWidget, LogsWidget } from "@gen/loco/user/v1/preferences_pb";

import { PartialError } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { useOnScreen } from "@/hooks/useOnScreen";
import { observabilityPath } from "@/lib/routes";
import { LogPreview } from "@/pages/observability/LogPreview";
import { withResources } from "@/pages/observability/query";

import { useLogsRead } from "./useLogsRead";
import { LIST_ROWS, type DashboardScope } from "./widgets";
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
		// The newest line is the last one, so the card opens scrolled to its end.
		<Section
			className="[&>div:last-child]:flex-col-reverse"
			bodyClassName="mb-auto"
			title="Logs"
			meta={<WidgetNotes widget={widget} scope={scope} selection={selection} spanMs={spanMs} />}
		>
			<div ref={ref} className="p-2">
				{selection.gone ? (
					<GoneResources />
				) : selection.error !== null ? (
					<PartialError
						title="Couldn’t load logs"
						error={selection.error}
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
						lines={LIST_ROWS}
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
