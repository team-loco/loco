import type { DashboardWidget } from "@gen/loco/user/v1/preferences_pb";

import { EmptyState } from "@/components/design/EmptyState";
import { FactChips } from "@/components/design/FactChips";

import type { Selection } from "./useSelections";
import { widgetNotes, type DashboardScope } from "./widgets";

/** A card header's chips for where the widget differs from the dashboard. */
export function WidgetNotes({
	widget,
	scope,
	selection,
	spanMs,
}: {
	widget: DashboardWidget;
	scope: DashboardScope;
	/** The span the card reads, where it follows a range. */
	spanMs?: number;
	selection?: Selection;
}) {
	const found = selection && { names: selection.resources.map((r) => r.name), missing: selection.missing };
	return <FactChips facts={widgetNotes(widget, spanMs, scope.rangeMs, found)} />;
}

/** The body of a widget whose chosen resources are all unreadable or outside the environment. */
export function GoneResources() {
	return (
		<EmptyState title="The chosen resources are unavailable">
			They aren’t in this environment or you can’t read them. Choose others under Customize.
		</EmptyState>
	);
}
