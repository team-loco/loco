import { fromBinary } from "@bufbuild/protobuf";
import { base64Decode } from "@bufbuild/protobuf/wire";
import { createValidator } from "@bufbuild/protovalidate";
import { DashboardLayoutSchema, type DashboardWidget } from "@gen/loco/user/v1/preferences_pb";

import { LAYOUT_FRAGMENT, MAX_LAYOUT_PAYLOAD } from "@/lib/shared-layout";

import { LAYOUT_FORMAT } from "./share-link";

export type SharedLayout = { widgets: DashboardWidget[] } | { problem: string };

const BROKEN = { problem: "This link is broken. Ask for it to be copied again." };
const TOO_LARGE = { problem: "This link is too large to be a dashboard layout." };
const NEWER = { problem: "This link is from a newer version of Loco. Reload the page, then try again." };

// Checks the limits the proto declares, which are the ones the API holds a saved layout to.
const validator = createValidator();

/** The layout a pasted or opened link carries, or why it carries none. The link is anyone's text. */
export function readLayoutLink(link: string): SharedLayout {
	const at = link.indexOf(LAYOUT_FRAGMENT);
	if (at === -1) return BROKEN;
	const payload = link.slice(at + LAYOUT_FRAGMENT.length).trim();
	if (payload.length > MAX_LAYOUT_PAYLOAD) return TOO_LARGE;
	const [, format, data] = /^([1-9]\d*)\.([\w-]+)$/.exec(payload) ?? [];
	if (format === undefined || data === undefined) return BROKEN;
	if (Number(format) > LAYOUT_FORMAT) return NEWER;
	let layout;
	try {
		layout = fromBinary(DashboardLayoutSchema, base64Decode(data));
	} catch {
		return BROKEN;
	}
	// A kind of widget added since this version decodes as no settings at all.
	if (layout.widgets.some((widget) => widget.settings.case === undefined)) return NEWER;
	const valid = validator.validate(DashboardLayoutSchema, layout).kind === "valid";
	return valid && layout.widgets.length > 0 ? { widgets: layout.widgets } : BROKEN;
}
