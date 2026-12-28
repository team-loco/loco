import { create, toBinary } from "@bufbuild/protobuf";
import { base64Encode } from "@bufbuild/protobuf/wire";
import { DashboardLayoutSchema, type DashboardWidget } from "@gen/loco/user/v1/preferences_pb";

import { LAYOUT_FRAGMENT, MAX_LAYOUT_PAYLOAD } from "@/lib/shared-layout";

import { withSetting } from "./widgets";

/** The version of the payload's encoding, written before it. */
export const LAYOUT_FORMAT = 1;

export function hasLogQuery(widget: DashboardWidget): boolean {
	return widget.settings.case === "logs" && widget.settings.value.query !== "";
}

/** A log query is free text that can hold names or secrets, so a link neither carries nor gives one. */
export function withoutLogQuery(widget: DashboardWidget): DashboardWidget {
	return hasLogQuery(widget) ? withSetting(widget, "query", "") : widget;
}

/** The link that carries a layout; undefined when the layout is too large for one. */
export function layoutLink(origin: string, widgets: readonly DashboardWidget[]): string | undefined {
	const shared = widgets.map(withoutLogQuery);
	const bytes = toBinary(DashboardLayoutSchema, create(DashboardLayoutSchema, { widgets: shared }));
	// The count tells a link cut between two widgets from a shorter layout.
	const payload = `${LAYOUT_FORMAT.toString()}.${shared.length.toString()}.${base64Encode(bytes, "url")}`;
	return payload.length > MAX_LAYOUT_PAYLOAD ? undefined : `${origin}/dashboard${LAYOUT_FRAGMENT}${payload}`;
}
