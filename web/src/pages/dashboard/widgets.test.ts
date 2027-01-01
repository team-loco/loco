import { create, fromBinary, toBinary } from "@bufbuild/protobuf";
import { DashboardWidgetSchema, ErrorStatuses, type DashboardWidget } from "@gen/loco/user/v1/preferences_pb";
import { describe, expect, test } from "bun:test";

import { countChanges as count } from "./layout";
import {
	namedResources,
	pickSetting,
	shortSpan,
	widgetKind,
	widgetNotes,
	widgetSpanMs,
	withRange,
	withSetting,
} from "./widgets";

const countChanges = (saved: DashboardWidget[], draft: DashboardWidget[]) => count(saved, draft, new Set());

const HOUR_MS = 3_600_000;
const DAY_MS = 24 * HOUR_MS;

const errors = create(DashboardWidgetSchema, {
	id: "e",
	width: 6,
	height: 5,
	settings: { case: "errors", value: { statuses: ErrorStatuses.SERVER } },
});

/** The widget with field 99 on it and on its settings, as a newer server may send. */
function newer(widget: DashboardWidget): DashboardWidget {
	const unknown = [{ no: 99, wireType: 0, data: new Uint8Array([1]) }];
	const value = { ...widget.settings.value, $unknown: unknown };
	return { ...widget, $unknown: unknown, settings: { ...widget.settings, value } as DashboardWidget["settings"] };
}

describe("editing a widget", () => {
	test("a setting and a range keep what this version does not know", () => {
		const edited = withRange(withSetting(newer(errors), "statuses", ErrorStatuses.CLIENT_AND_SERVER), 3600);
		const read = fromBinary(DashboardWidgetSchema, toBinary(DashboardWidgetSchema, edited));
		expect(read.$unknown).toHaveLength(1);
		expect(read.settings.value?.$unknown).toHaveLength(1);
		expect(read.rangeSeconds).toBe(3600);
	});

	test("counts as a change until it is put back", () => {
		const resourced = withSetting(errors, "resourceIds", ["a"]);
		expect(countChanges([errors], [resourced])).toBe(1);
		expect(countChanges([errors], [withSetting(resourced, "resourceIds", [])])).toBe(0);
		expect(countChanges([errors], [withRange(errors, 3600)])).toBe(1);
		expect(countChanges([errors], [withRange(withRange(errors, 3600), undefined)])).toBe(0);
	});

	test("names the resources of whichever setting lists them", () => {
		const map = create(DashboardWidgetSchema, {
			settings: { case: "serviceMap", value: { hiddenResourceIds: ["h"] } },
		});
		expect(namedResources(map)).toEqual(["h"]);
		expect(namedResources(create(DashboardWidgetSchema, { settings: { case: "allocated", value: {} } }))).toEqual([]);
	});
});

describe("what a widget shows", () => {
	test("its own range within what is retained, else the dashboard's", () => {
		expect(widgetSpanMs(errors, DAY_MS, 30 * DAY_MS)).toBe(DAY_MS);
		expect(widgetSpanMs(withRange(errors, 3600), DAY_MS, 30 * DAY_MS)).toBe(HOUR_MS);
		expect(widgetSpanMs(withRange(errors, 30 * 86_400), DAY_MS, 7 * DAY_MS)).toBe(7 * DAY_MS);
	});

	test("a span reads as the range switch writes it", () => {
		expect([HOUR_MS, DAY_MS, 7 * DAY_MS, 30 * DAY_MS].map(shortSpan)).toEqual(["1h", "24h", "7d", "30d"]);
	});

	test("says nothing while it matches the dashboard", () => {
		expect(widgetNotes(errors, DAY_MS, DAY_MS, { names: [], missing: 0 })).toEqual([]);
	});

	test("says where its range, resources and counting differ", () => {
		const widget = withSetting(errors, "statuses", ErrorStatuses.CLIENT_AND_SERVER);
		expect(widgetNotes(widget, HOUR_MS, DAY_MS, { names: ["api"], missing: 2 })).toEqual([
			{ label: "Range", value: "Past hour" },
			{ label: "Only", value: "api" },
			{ label: "Unavailable", value: "2 resources" },
			{ label: "Counts", value: "4xx and 5xx" },
		]);
	});

	test("a widget with a fixed window says so while the dashboard shows another", () => {
		const events = create(DashboardWidgetSchema, { settings: { case: "errorEvents", value: {} } });
		expect(widgetNotes(events, undefined, 7 * DAY_MS, undefined)).toEqual([{ label: "Range", value: "Past 24 hours" }]);
		expect(widgetNotes(events, undefined, undefined, undefined)).toEqual([]);
	});
});

test("a region picked for one resource leaves with it", () => {
	const chart = create(DashboardWidgetSchema, {
		settings: { case: "resourceChart", value: { resourceId: "a", region: "east" } },
	});
	const resource = widgetKind(chart)!.settings!.find((s) => s.control === "resource")!;
	expect(pickSetting(chart, resource, "b").settings.value).toMatchObject({ resourceId: "b", region: "" });
	expect(pickSetting(chart, resource, "a").settings.value).toMatchObject({ region: "east" });
	expect(namedResources(chart)).toEqual(["a"]);
});
