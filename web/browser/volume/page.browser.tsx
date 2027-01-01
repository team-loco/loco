import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { EnvironmentKind } from "@gen/loco/environment/v1/environment_pb";
import {
	EnvironmentStatusSchema,
	ResourceSchema,
	ResourceService,
	ResourceStatus,
	ResourceType,
} from "@gen/loco/resource/v1/resource_pb";

import { renderResource, settingsFixture } from "../settings/settings-fixture";

const ROUTE = "/org/org-1/wks/ws-1/resource/res-1?env=production";

function volumeFixture({ usedBy = false, detached = false, deleting = false, sizeGib = 10, minSizeGib = 1 } = {}) {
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
				spec: { spec: { case: "volume", value: { region: "us-va-1", sizeGib } } },
				volume: {
					minSizeGib,
					...(usedBy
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
					...(deleting ? { deleteAfter: timestampFromMs(Date.UTC(2027, 0, 3)) } : {}),
				},
			},
		],
		environmentStatuses: deleting ? [{ environmentId: "env-1", status: ResourceStatus.DELETING }] : [],
	});
	fixture.state.resource = volume;
	fixture.api.on(ResourceService, {
		getResource: () => ({ resource: volume }),
		listVolumeUsage: () => ({ volumes: [] }),
		deleteVolume: () => ({ deleteAfter: timestampFromMs(Date.UTC(2027, 0, 3)) }),
		restoreVolume: () => ({}),
	});
	return fixture;
}

test("a volume never measured says so instead of showing nothing used", async () => {
	await renderResource(volumeFixture(), { route: ROUTE });
	await expect.element(page.getByText("Not measured yet", { exact: false })).toBeVisible();
	await expect.element(page.getByRole("meter")).not.toBeInTheDocument();
});

test("deleting a volume asks for its name and sends it", async () => {
	const fixture = volumeFixture();
	await renderResource(fixture, { route: ROUTE });
	await page.getByRole("button", { name: "More actions", exact: true }).click();
	await page.getByRole("menuitem", { name: "Delete volume", exact: true }).click();
	const dialog = page.getByRole("alertdialog");
	await expect.element(dialog.getByRole("button", { name: "Delete volume", exact: true })).toBeDisabled();
	await dialog.getByRole("textbox").fill("pgdata");
	await dialog.getByRole("button", { name: "Delete volume", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "deleteVolume")).toHaveLength(1);
	expect(fixture.api.requests(ResourceService, "deleteVolume")[0]).toMatchObject({
		environmentId: "env-1",
		confirmSlug: "pgdata",
		skipRetention: false,
	});
});

test("a volume in use can't be deleted and says what uses it", async () => {
	await renderResource(volumeFixture({ usedBy: true }), { route: ROUTE });
	await expect.element(page.getByRole("link", { name: "api", exact: true })).toBeVisible();
	await page.getByRole("button", { name: "More actions", exact: true }).click();
	await expect
		.element(page.getByRole("menuitem", { name: "Delete volume", exact: true }))
		.toHaveAttribute("aria-disabled", "true");
});

test("a preview's volume is not promised back after a delete", async () => {
	await renderResource(volumeFixture(), {
		route: `${ROUTE}&tab=settings`,
		environments: [
			{ id: "env-1", workspaceId: "ws-1", slug: "production", name: "pr-1", kind: EnvironmentKind.PREVIEW },
		],
	});
	await expect
		.element(page.getByText("Delete the volume and its files right away. This can't be undone.", { exact: true }))
		.toBeVisible();
	await expect.element(page.getByText("You can restore", { exact: false })).not.toBeInTheDocument();
});

test("a volume still held by an older version says to wait, not to detach", async () => {
	await renderResource(volumeFixture({ usedBy: true, detached: true }), { route: ROUTE });
	await expect.element(page.getByText("still runs a version that uses this volume", { exact: false })).toBeVisible();
	const steps = "To free it, deploy a version that starts successfully, or delete the service.";
	await expect.element(page.getByText(steps, { exact: false })).toBeVisible();
	await expect.element(page.getByText("detach it in the settings", { exact: false })).not.toBeInTheDocument();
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
					region: "us-va-1",
					status: ResourceStatus.DEGRADED,
					message: "Loco could not set up or grow the volume's disk.",
					detail,
				},
			],
		}),
	];
	await renderResource(fixture, { route: ROUTE });
	await expect.element(page.getByText("Degraded", { exact: true })).toBeVisible();
	await expect
		.element(page.getByText("Loco could not set up or grow the volume's disk.", { exact: true }))
		.toBeVisible();
	await expect.element(page.getByText(detail, { exact: true })).toBeVisible();
});

const NOT_TAKEN = "The disk hasn't taken this size yet. You can go back to as little as 10 GiB.";

test("a size the disk has taken is not said to be waiting", async () => {
	await renderResource(volumeFixture({ sizeGib: 10, minSizeGib: 10 }), { route: `${ROUTE}&tab=settings` });
	await expect.element(page.getByText("A disk can grow, and never shrinks.", { exact: true })).toBeVisible();
	await expect.element(page.getByText("hasn't taken this size", { exact: false })).not.toBeInTheDocument();
});

test("a size the disk hasn't taken can be taken back, no lower than the API allows", async () => {
	const fixture = volumeFixture({ sizeGib: 20, minSizeGib: 10 });
	await renderResource(fixture, { route: `${ROUTE}&tab=settings` });
	await expect.element(page.getByText(NOT_TAKEN, { exact: true })).toBeVisible();
	const size = page.getByRole("textbox", { name: "Size" });
	const tooSmall = page.getByText("A disk never shrinks. Enter at least 10 GiB.", { exact: true });
	await size.fill("9");
	await expect.element(tooSmall).toBeVisible();
	await size.fill("10");
	await expect.element(tooSmall).not.toBeInTheDocument();
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "updateResource")).toHaveLength(1);
	expect(fixture.api.requests(ResourceService, "updateResource")[0]).toMatchObject({ volumeSizeGib: 10 });
});

test("a volume being deleted can be restored", async () => {
	const fixture = volumeFixture({ deleting: true });
	await renderResource(fixture, { route: ROUTE });
	await expect.element(page.getByText("Being deleted", { exact: true })).toBeVisible();
	await page.getByRole("button", { name: "Restore", exact: true }).click();
	await expect.poll(() => fixture.api.requests(ResourceService, "restoreVolume")).toHaveLength(1);
});
