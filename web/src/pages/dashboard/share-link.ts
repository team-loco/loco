import { create, toBinary } from "@bufbuild/protobuf";
import { base64Encode } from "@bufbuild/protobuf/wire";
import { DashboardLayoutSchema, type DashboardWidget } from "@gen/loco/user/v1/preferences_pb";

import { LAYOUT_FRAGMENT, MAX_LAYOUT_PAYLOAD } from "@/lib/shared-layout";

import { withSetting } from "./widgets";

/** The version of the payload's encoding, written before it. */
export const LAYOUT_FORMAT = 1;

/** A log query is free text that can hold names or secrets, so a link carries none. */
export function hasLogQuery(widget: DashboardWidget): boolean {
	return widget.settings.case === "logs" && widget.settings.value.query !== "";
}

/** The link that carries a layout; undefined when the layout is too large for one. */
export function layoutLink(origin: string, widgets: readonly DashboardWidget[]): string | undefined {
	const shared = widgets.map((widget) => (hasLogQuery(widget) ? withSetting(widget, "query", "") : widget));
	const bytes = toBinary(DashboardLayoutSchema, create(DashboardLayoutSchema, { widgets: shared }));
	const payload = `${LAYOUT_FORMAT.toString()}.${base64Encode(bytes, "url")}`;
	return payload.length > MAX_LAYOUT_PAYLOAD ? undefined : `${origin}/dashboard${LAYOUT_FRAGMENT}${payload}`;
}
