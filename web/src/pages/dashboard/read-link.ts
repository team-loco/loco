import { fromBinary } from "@bufbuild/protobuf";
import { base64Decode } from "@bufbuild/protobuf/wire";
import { createValidator } from "@bufbuild/protovalidate";
import { DashboardLayoutSchema, type DashboardWidget } from "@gen/loco/user/v1/preferences_pb";

import { LAYOUT_FRAGMENT, MAX_LAYOUT_PAYLOAD } from "@/lib/shared-layout";

import { LAYOUT_FORMAT, withoutLogQuery } from "./share-link";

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
	// A newer format is free to change everything after its number.
	const format = Number(/^([1-9]\d*)\./.exec(payload)?.[1]);
	if (format > LAYOUT_FORMAT) return NEWER;
	const [, count, data] = /^[1-9]\d*\.(\d+)\.([\w-]+)$/.exec(payload) ?? [];
	if (count === undefined || data === undefined) return BROKEN;
	let layout;
	try {
		layout = fromBinary(DashboardLayoutSchema, base64Decode(data));
	} catch {
		return BROKEN;
	}
	if (layout.widgets.length === 0 || layout.widgets.length !== Number(count)) return BROKEN;
	// A kind of widget added since this version decodes as no settings at all.
	if (layout.widgets.some((widget) => widget.settings.case === undefined)) return NEWER;
	const result = validator.validate(DashboardLayoutSchema, layout);
	if (result.kind === "valid") return { widgets: layout.widgets.map(withoutLogQuery) };
	// So does a choice added since this version, as a value the proto does not define.
	const unknownChoices = result.violations?.every((violation) => violation.ruleId === "enum.defined_only") === true;
	return unknownChoices ? NEWER : BROKEN;
}
