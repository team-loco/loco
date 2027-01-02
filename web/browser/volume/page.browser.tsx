import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { EnvironmentKind } from "@gen/loco/environment/v1/environment_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import {
	EnvironmentStatusSchema,
	ResourceSchema,
	ResourceService,
	ResourceStatus,
	ResourceType,
	RunSettingsSchema,
} from "@gen/loco/resource/v1/resource_pb";

import { renderResource, settingsFixture } from "../settings/settings-fixture";

const ROUTE = "/org/org-1/wks/ws-1/resource/res-1?env=production";
const REGION = "us-va-1";
const GIB = 1024 ** 3;
const DAY_MS = 86_400_000;
const HOUR_MS = 3_600_000;

interface State {
	usedBy?: boolean;
	detached?: boolean;
	/** Hours until the volume is gone for good. */
	deletingHours?: number;
	sizeGib?: number;
	minSizeGib?: number;
	/** GiB used of the volume's size when last measured. */
	usedGib?: number;
}

function volumeFixture({ usedBy, detached = false, deletingHours, sizeGib = 10, minSizeGib, usedGib }: State = {}) {
	const fixture = settingsFixture({ deployed: false });
	const volume = create(ResourceSchema, {
		id: "res-1",
		workspaceId: "ws-1",
		slug: "pgdata",
		name: "pgdata",
		type: ResourceType.VOLUME,
		environments: [
			{
				environmentId: "env-1",
				revision: 4n,
				spec: { spec: { case: "volume", value: { region: REGION, sizeGib } } },
				volume: {
					minSizeGib: minSizeGib ?? sizeGib,
					...(usedBy === true
						? {
								usedBy: {
									resourceId: "res-2",
									resourceSlug: "api",
									resourceName: "api",
									resourceType: ResourceType.SERVICE,
									detached,
								},
							}
						: {}),
					...(deletingHours === undefined
						? {}
						: { deleteAfter: timestampFromMs(Date.now() + deletingHours * HOUR_MS) }),
				},
			},
		],
		environmentStatuses:
			deletingHours === undefined ? [] : [{ environmentId: "env-1", status: ResourceStatus.DELETING }],
	});
	const service = create(ResourceSchema, {
		id: "res-2",
		workspaceId: "ws-1",
		slug: "api",
		name: "api",
		type: ResourceType.SERVICE,
		environments: [
			{
				environmentId: "env-1",
				runRevision: 2n,
				spec: { spec: { case: "service", value: { regions: { [REGION]: { enabled: true } } } } },
				run: create(RunSettingsSchema, {
					env: { LOG_LEVEL: "info" },
					volume: { volumeId: "res-1", path: "/var/lib/data" },
				}),
			},
		],
	});
	fixture.state.resource = volume;
	fixture.api.on(ResourceService, {
		getResource: ({ key }) => ({ resource: key.value === "res-2" ? service : volume }),
		listVolumeUsage: () => ({
			volumes:
				usedGib === undefined
					? []
					: [{ resourceId: "res-1", usedBytes: BigInt(usedGib * GIB), capacityBytes: BigInt(sizeGib * GIB) }],
		}),
		listVolumeBackups: () => ({ enabled: true, backups: {} }),
		listRegions: () => ({ regions: [{ region: REGION, volumes: true }] }),
		deleteVolume: () => ({ deleteAfter: timestampFromMs(Date.now() + 48 * HOUR_MS) }),
		restoreVolume: () => ({}),
		updateResource: () => ({}),
	});
	return { ...fixture, volume, service };
}

const button = (name: string) => page.getByRole("button", { name, exact: true });
const dialog = () => page.getByRole("dialog");
const confirm = () => page.getByRole("alertdialog");
const text = (value: string) => page.getByText(value, { exact: true });
const updates = (fixture: ReturnType<typeof volumeFixture>) => fixture.api.requests(ResourceService, "updateResource");
const NEARLY_FULL = "This volume is nearly full. Writes fail when it fills up.";

test("a volume never measured says so instead of showing nothing used", async () => {
	await renderResource(volumeFixture(), { route: ROUTE });
	await expect.element(text("Not measured yet")).toBeVisible();
	await expect.element(text("Loco measures a volume while a service or job uses it.")).toBeVisible();
});

test("a volume shows what uses it, where it is mounted and how full it is", async () => {
	await renderResource(volumeFixture({ usedBy: true, usedGib: 3 }), { route: ROUTE });
	await expect.element(text("Attached")).toBeVisible();
	await expect.element(page.getByRole("link", { name: "Back to api", exact: true })).toBeVisible();
	await expect.element(text("/var/lib/data")).toBeVisible();
	await expect.element(text("3 GiB")).toBeVisible();
	await expect.element(button("Attach to a resource")).not.toBeInTheDocument();
	await expect.element(text(NEARLY_FULL)).not.toBeInTheDocument();
});

for (const [usedGib, warns] of [
	[85, true],
	[84, false],
] as const) {
	test(`a volume ${usedGib}% full ${warns ? "warns and offers to grow" : "does not warn"}`, async () => {
		await renderResource(volumeFixture({ sizeGib: 100, usedGib }), { route: ROUTE });
		await expect.element(text(`${usedGib} GiB`)).toBeVisible();
		if (!warns) {
			await expect.element(text(NEARLY_FULL)).not.toBeInTheDocument();
			return;
		}
		await expect.element(text(NEARLY_FULL)).toBeVisible();
		await button("Grow volume").click();
		await expect.element(dialog()).toBeVisible();
	});
}

test("growing a volume sends the new size and says the most it can be", async () => {
	const fixture = volumeFixture({ sizeGib: 10 });
	fixture.api.on(OrgService, {
		getOrgLimits: () => ({ limits: { limits: { volumeStorageGib: 100 }, volumeSizeGib: 40n } }),
	});
	await renderResource(fixture, { route: ROUTE });
	await button("Grow").click();
	const size = dialog().getByRole("textbox", { name: "Size" });
	const submit = dialog().getByRole("button", { name: "Grow", exact: true });
	await expect.element(dialog().getByText("Max 70 GiB")).toBeVisible();
	await expect.element(submit).toBeDisabled();
	await size.fill("9");
	await expect.element(text("A disk never shrinks. Enter at least 10 GiB.")).toBeVisible();
	await expect.element(submit).toBeDisabled();
	await size.fill("71");
	await expect.element(text("The most it can be is 70 GiB.")).toBeVisible();
	await expect.element(submit).toBeDisabled();
	await size.fill("20");
	await submit.click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]).toMatchObject({ volumeSizeGib: 20, environmentId: "env-1", revision: 4n });
});

test("a size the disk hasn't taken can be taken back, no lower than the API allows", async () => {
	const fixture = volumeFixture({ sizeGib: 20, minSizeGib: 10 });
	await renderResource(fixture, { route: ROUTE });
	await button("Grow").click();
	await expect.element(dialog().getByText(/You can go back to as little as 10 GiB/)).toBeVisible();
	await dialog().getByRole("textbox", { name: "Size" }).fill("10");
	await dialog().getByRole("button", { name: "Grow", exact: true }).click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]).toMatchObject({ volumeSizeGib: 10 });
});

test("a refused size says why in the dialog", async () => {
	const fixture = volumeFixture();
	fixture.api.on(ResourceService, {
		updateResource: () => {
			throw new ConnectError("the organization is out of volume storage", Code.FailedPrecondition);
		},
	});
	await renderResource(fixture, { route: ROUTE });
	await button("Grow").click();
	await dialog().getByRole("textbox", { name: "Size" }).fill("20");
	await dialog().getByRole("button", { name: "Grow", exact: true }).click();
	await expect.element(dialog().getByRole("alert")).toMatchTextContent("out of volume storage");
});

test("renaming a volume sends only what changed", async () => {
	const fixture = volumeFixture();
	await renderResource(fixture, { route: ROUTE });
	await button("More actions").click();
	await page.getByRole("menuitem", { name: "Edit name and description", exact: true }).click();
	await expect.element(dialog().getByRole("button", { name: "Save", exact: true })).toBeDisabled();
	await dialog().getByRole("textbox", { name: "Description" }).fill("Postgres files");
	await dialog().getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]).toMatchObject({ description: "Postgres files" });
	expect(updates(fixture)[0]?.name).toBeUndefined();
});

test("deleting a volume asks for its name and sends it", async () => {
	const fixture = volumeFixture();
	await renderResource(fixture, { route: ROUTE });
	await expect.element(text("Not attached")).toBeVisible();
	await button("Delete volume").click();
	const send = confirm().getByRole("button", { name: "Delete volume", exact: true });
	await expect.element(send).toBeDisabled();
	await confirm().getByRole("textbox").fill("pgdata");
	await send.click();
	await expect.poll(() => fixture.api.requests(ResourceService, "deleteVolume")).toHaveLength(1);
	expect(fixture.api.requests(ResourceService, "deleteVolume")[0]).toMatchObject({
		environmentId: "env-1",
		confirmSlug: "pgdata",
		skipRetention: false,
	});
});

test("a volume in use can't be deleted until it is detached", async () => {
	await renderResource(volumeFixture({ usedBy: true }), { route: ROUTE });
	await expect.element(button("Delete volume")).toBeDisabled();
	await expect.element(text("A volume that a resource still uses cannot be deleted. Detach it first.")).toBeVisible();
});

test("detaching saves the service's run settings without the volume", async () => {
	const fixture = volumeFixture({ usedBy: true });
	await renderResource(fixture, { route: ROUTE });
	await button("Detach from api").click();
	await confirm().getByRole("button", { name: "Detach from api", exact: true }).click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]).toMatchObject({
		resourceId: "res-2",
		runRevision: 2n,
		run: { env: { LOG_LEVEL: "info" } },
	});
	expect(updates(fixture)[0]?.run?.volume).toBeUndefined();
});

test("a service that loco.yaml manages keeps its volume", async () => {
	const fixture = volumeFixture({ usedBy: true });
	fixture.service.partial = "shop";
	await renderResource(fixture, { route: ROUTE });
	await expect.element(button("Detach from api")).toBeDisabled();
});

test("a preview's volume is not promised back after a delete", async () => {
	await renderResource(volumeFixture(), {
		route: ROUTE,
		environments: [
			{ id: "env-1", workspaceId: "ws-1", slug: "production", name: "pr-1", kind: EnvironmentKind.PREVIEW },
		],
	});
	await expect.element(text("Delete the volume and its files right away. This can't be undone.")).toBeVisible();
	await expect.element(page.getByText("You can restore", { exact: false })).not.toBeInTheDocument();
});

test("a volume still held by an older version says to wait, not to detach", async () => {
	await renderResource(volumeFixture({ usedBy: true, detached: true }), { route: ROUTE });
	await expect.element(text("Detached, still running")).toBeVisible();
	const steps = "To free it, deploy a version that starts successfully, or delete the service.";
	await expect.element(page.getByText(steps, { exact: false })).toBeVisible();
	await expect.element(button("Detach from api")).not.toBeInTheDocument();
});

test("a volume with a disk problem says what and why", async () => {
	const fixture = volumeFixture();
	const detail = "the node that holds the disk has no room to grow it to 20Gi; it keeps its current size and its data";
	fixture.state.resource.environmentStatuses = [
		create(EnvironmentStatusSchema, {
			environmentId: "env-1",
			status: ResourceStatus.DEGRADED,
			regions: [
				{
					region: REGION,
					status: ResourceStatus.DEGRADED,
					message: "Loco could not set up or grow the volume's disk.",
					detail,
				},
			],
		}),
	];
	await renderResource(fixture, { route: ROUTE });
	await expect.element(text("Degraded")).toBeVisible();
	await expect.element(text("Loco could not set up or grow the volume's disk.")).toBeVisible();
	await expect.element(text(detail)).toBeVisible();
});

test("a volume being deleted counts down and can be restored", async () => {
	const fixture = volumeFixture({ deletingHours: 24 });
	fixture.api.on(ResourceService, { listWorkspaceResources: () => ({ resources: [fixture.volume] }) });
	await renderResource(fixture, { route: ROUTE });
	await expect.element(text("Deleting")).toBeVisible();
	await expect.element(text("24 hours")).toBeVisible();
	await expect.element(button("Grow")).toBeDisabled();
	await button("Restore").click();
	await expect.poll(() => fixture.api.requests(ResourceService, "restoreVolume")).toHaveLength(1);
});

test("the ring holds the share of the time still left to restore", async () => {
	const fixture = volumeFixture({ deletingHours: 12 });
	const config = { volumeRetention: { seconds: 172_800n } };
	fixture.api.on(ConfigService, { getConfig: () => config });
	await renderResource(fixture, { route: ROUTE });
	await expect
		.poll(() =>
			parseFloat(document.querySelector('[data-slot="retention-left"]')?.getAttribute("stroke-dasharray") ?? ""),
		)
		.toBeCloseTo(0.25, 2);
});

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
	const chart = page.getByRole("img", { name: "Space used over the last 30 days" });
	await expect.element(chart).toBeVisible();
	await userEvent.hover(chart.element().querySelector(".recharts-area-curve")!);
	await expect.element(page.getByText(/^(1|3) GiB used$/)).toBeVisible();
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
