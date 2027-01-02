import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { ResourceSchema, ResourceService, ResourceType } from "@gen/loco/resource/v1/resource_pb";

import { renderResource, settingsFixture } from "../settings/settings-fixture";

const ROUTE = "/org/org-1/wks/ws-1/resource/res-1?env=production";
const GIB = 1024 ** 3;
const DAY_MS = 86_400_000;

function volumeFixture() {
	const fixture = settingsFixture({ deployed: false });
	fixture.state.resource = create(ResourceSchema, {
		id: "res-1",
		workspaceId: "ws-1",
		slug: "pgdata",
		name: "pgdata",
		type: ResourceType.VOLUME,
		environments: [
			{
				environmentId: "env-1",
				spec: { spec: { case: "volume", value: { region: "us-va-1", sizeGib: 10 } } },
				volume: { minSizeGib: 10 },
			},
		],
	});
	fixture.api.on(ResourceService, {
		listVolumeUsage: () => ({ volumes: [] }),
		listVolumeBackups: () => ({ enabled: true, backups: {} }),
		listRegions: () => ({ regions: [{ region: "us-va-1", volumes: true }] }),
	});
	return fixture;
}

const button = (name: string) => page.getByRole("button", { name, exact: true });
const chart = () => page.getByRole("img", { name: "Space used over the last 30 days" });

/** Points at the chart's last day, where the newest reading is. */
async function hoverLastDay() {
	await expect.element(chart()).toBeVisible();
	const { width, height } = chart().element().getBoundingClientRect();
	await chart().hover({ position: { x: width - 6, y: height / 2 } });
}

function readings(metricName: string) {
	const today = Math.floor(Date.now() / DAY_MS) * DAY_MS;
	const values = metricName === "k8s.volume.capacity" ? [10, 10] : [9, 7];
	const points = values.map((gib, i) => ({ timestamp: timestampFromMs(today - (1 - i) * DAY_MS), value: gib * GIB }));
	return { series: [{ resourceId: "res-1", points }] };
}

test("the usage chart reads a daily capacity and free space of the volume over 30 days", async () => {
	const fixture = volumeFixture();
	fixture.api.on(ObservabilityService, {
		queryMetrics: ({ params }) => readings(params!.metricName),
	});
	await renderResource(fixture, { route: ROUTE });
	await hoverLastDay();
	await expect.element(page.getByText("3 GiB used", { exact: true })).toBeVisible();
	const sent = fixture.api.requests(ObservabilityService, "queryMetrics");
	expect(sent.map((request) => request.params?.metricName).toSorted()).toEqual([
		"k8s.volume.available",
		"k8s.volume.capacity",
	]);
	const [first] = sent;
	expect(first?.scope).toMatchObject({ workspaceId: "ws-1", environmentId: "env-1", resourceIds: ["res-1"] });
	expect(first?.params?.intervalSeconds).toBe(86_400);
	const span = Number(first!.params!.endTime!.seconds - first!.params!.startTime!.seconds);
	expect(span).toBe(30 * 86_400);
});

test("a volume with no readings says so", async () => {
	await renderResource(volumeFixture(), { route: ROUTE });
	await expect.element(page.getByText(/^No readings in the last 30 days\./)).toBeVisible();
});

test("a usage history that fails to load says so and retries", async () => {
	const fixture = volumeFixture();
	let failing = true;
	fixture.api.on(ObservabilityService, {
		queryMetrics: ({ params }) => {
			if (failing) throw new ConnectError("unavailable", Code.Unavailable);
			return readings(params!.metricName);
		},
	});
	await renderResource(fixture, { route: ROUTE });
	await expect.element(page.getByRole("alert")).toMatchTextContent("Couldn’t load the usage history");
	failing = false;
	await button("Retry").click();
	await expect.element(page.getByRole("img", { name: "Space used over the last 30 days" })).toBeVisible();
});

test("a day of readings is labelled with its UTC date west of UTC", async () => {
	const fixture = volumeFixture();
	const today = Math.floor(Date.now() / DAY_MS) * DAY_MS;
	fixture.api.on(ObservabilityService, {
		queryMetrics: ({ params }) => {
			const gib = params!.metricName === "k8s.volume.capacity" ? 10 : 9;
			const points = [{ timestamp: timestampFromMs(today), value: gib * GIB }];
			return { series: [{ resourceId: "res-1", points }] };
		},
	});
	await renderResource(fixture, { route: ROUTE });
	await hoverLastDay();
	const day = new Intl.DateTimeFormat("en-US", { timeZone: "UTC", month: "short", day: "numeric", year: "numeric" });
	await expect.element(page.getByText(day.format(today), { exact: true })).toBeVisible();
});

test("a reading with no reading the day before or after gets a dot", async () => {
	const fixture = volumeFixture();
	const today = Math.floor(Date.now() / DAY_MS) * DAY_MS;
	fixture.api.on(ObservabilityService, {
		queryMetrics: ({ params }) => {
			const gib = params!.metricName === "k8s.volume.capacity" ? 10 : 9;
			const points = [9, 5, 1, 0].map((ago) => ({
				timestamp: timestampFromMs(today - ago * DAY_MS),
				value: gib * GIB,
			}));
			return { series: [{ resourceId: "res-1", points }] };
		},
	});
	await renderResource(fixture, { route: ROUTE });
	await expect.element(chart()).toBeVisible();
	const dots = () =>
		[...document.querySelectorAll('[data-slot="lone-reading"]')].filter((dot) => dot.getAttribute("r") !== "0");
	await expect.poll(() => dots().length).toBe(2);
});
