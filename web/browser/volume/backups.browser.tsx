import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import {
	ListVolumeBackupsResponseSchema,
	RegionAvailability,
	ResourceSchema,
	ResourceService,
	ResourceStatus,
	ResourceType,
} from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope } from "@gen/loco/token/v1/token_pb";
import { REFRESH_MS } from "@/pages/resource/model";

import { holdIntervals } from "../fixture";
import { renderResource, settingsFixture } from "../settings/settings-fixture";

const ROUTE = "/org/org-1/wks/ws-1/resource/res-1?env=production";
const OLD = "a".repeat(64);
const NEW = "b".repeat(64);
const GIB = 1024 ** 3;

const copies = [
	{ id: OLD, createdAt: timestampFromMs(Date.UTC(2026, 11, 30, 2)), sizeBytes: BigInt(GIB) },
	{ id: NEW, createdAt: timestampFromMs(Date.UTC(2026, 11, 31, 2)), sizeBytes: BigInt(2 * GIB) },
];

function volume(id: string, name: string, state: { deleting?: boolean; restoring?: boolean; failure?: string } = {}) {
	return create(ResourceSchema, {
		id,
		workspaceId: "ws-1",
		slug: name,
		name,
		type: ResourceType.VOLUME,
		environmentStatuses:
			state.failure === undefined
				? []
				: [
						{
							environmentId: "env-1",
							status: ResourceStatus.UNAVAILABLE,
							regions: [
								{
									region: "us-va-1",
									status: ResourceStatus.UNAVAILABLE,
									message: "Loco could not set up the disk.",
									detail: state.failure,
								},
							],
						},
					],
		environments: [
			{
				environmentId: "env-1",
				spec: { spec: { case: "volume", value: { region: "us-va-1", sizeGib: 10 } } },
				volume: {
					restoring: state.restoring ?? false,
					...(state.deleting === true ? { deleteAfter: timestampFromMs(Date.UTC(2027, 0, 3)) } : {}),
				},
			},
		],
	});
}

type Backups = MessageInitShape<typeof ListVolumeBackupsResponseSchema>;

function fixture(
	response: Backups = { enabled: true, backups: { backups: copies } },
	{ offline = false, deleting = false, restoring = false } = {},
) {
	const result = settingsFixture({ deployed: false });
	const source = volume("res-1", "pgdata", { deleting, restoring });
	result.state.resource = source;
	result.api.on(ResourceService, {
		getResource: () => ({ resource: source }),
		listVolumeUsage: () => ({ volumes: [] }),
		listVolumeBackups: () => create(ListVolumeBackupsResponseSchema, response),
		listRegions: () => ({
			regions: [
				{
					region: "us-va-1",
					availability: offline ? RegionAvailability.OFFLINE : RegionAvailability.AVAILABLE,
					volumes: true,
				},
			],
		}),
		createResource: () => ({ resourceId: "res-9" }),
	});
	return result;
}

const restoreButtons = () => page.getByRole("button", { name: /^Restore the backup from/ });
const dialog = () => page.getByRole("dialog", { name: "Restore a backup" });
const createButton = () => dialog().getByRole("button", { name: "Create volume", exact: true });

test("backups are listed newest first with their size", async () => {
	await renderResource(fixture(), { route: ROUTE });
	const rows = page.getByRole("table", { name: "Backups" }).getByRole("row");
	await expect.element(rows.nth(1)).toMatchTextContent("2 GiB");
	await expect.element(rows.nth(2)).toMatchTextContent("1 GiB");
	await expect.element(restoreButtons()).toHaveLength(2);
});

for (const [when, response, note] of [
	["the region makes none", { enabled: false, backups: {} }, "This region makes no backups."],
	[
		"none is made yet",
		{ enabled: true, backups: {} },
		"No backups yet. Loco makes the first one within a day after a service or job first uses the volume.",
	],
	[
		"the region never reported",
		{ enabled: true },
		"The region hasn't reported yet, so this volume's backups aren't known.",
	],
	[
		"a region never heard from has backups off",
		{ enabled: false },
		"The region hasn't reported yet, so this volume's backups aren't known.",
	],
	[
		"the region reported and never made a backup",
		{ enabled: false, regionReportedAt: timestampFromMs(0) },
		"This region makes no backups.",
	],
	["one is being made", { enabled: true, backups: { runningSince: timestampFromMs(0) } }, "A backup is being made."],
] as const) {
	test(`when ${when}, the section says so`, async () => {
		await renderResource(fixture(response), { route: ROUTE });
		await expect.element(page.getByText(note, { exact: true })).toBeVisible();
		await expect.element(page.getByRole("table", { name: "Backups" })).not.toBeInTheDocument();
	});
}

test("backups of a region without backup storage stay listed and say why they can't be restored", async () => {
	await renderResource(fixture({ enabled: false, backups: { backups: copies } }), { route: ROUTE });
	await expect.element(page.getByText("This region makes no new backups.", { exact: true })).toBeVisible();
	await expect.element(restoreButtons().first()).toBeDisabled();
	await expect.element(restoreButtons().first()).toHaveAttribute("title", "This region can’t restore backups");
});

test("a failed backup shows why and when, and keeps the list", async () => {
	const failure = { failedAt: timestampFromMs(Date.UTC(2027, 0, 1, 2)), reason: "the store refused the upload" };
	await renderResource(fixture({ enabled: true, backups: { backups: copies, failure } }), { route: ROUTE });
	await expect.element(page.getByText("The last backup failed", { exact: true })).toBeVisible();
	await expect.element(page.getByText("the store refused the upload", { exact: true })).toBeVisible();
	await expect.element(page.getByText(/^It failed on /)).toBeVisible();
	await expect.element(restoreButtons()).toHaveLength(2);
});

test("a grant on the volume alone lists its backups without reading the regions, also after Retry", async () => {
	const result = fixture();
	let failing = true;
	result.api.on(ResourceService, {
		listRegions: () => {
			throw new ConnectError("not found", Code.NotFound);
		},
		listVolumeBackups: () => {
			if (failing) throw new ConnectError("unavailable", Code.Unavailable);
			return { enabled: true, backups: { backups: copies } };
		},
	});
	const scopes = [Scope.READ, Scope.WRITE].map((scope) => ({
		entityType: EntityType.RESOURCE,
		entityId: "res-1",
		scope,
	}));
	await renderResource(result, { route: ROUTE, scopes });
	await expect.element(page.getByRole("alert")).toMatchTextContent("Couldn’t load backups");
	failing = false;
	await page.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(restoreButtons()).toHaveLength(2);
	await expect.element(page.getByRole("alert")).not.toBeInTheDocument();
	expect(result.api.requests(ResourceService, "listRegions")).toHaveLength(0);
});

test("a region that is online has no offline line", async () => {
	const regionReportedAt = timestampFromMs(Date.UTC(2026, 11, 31, 3));
	await renderResource(fixture({ enabled: true, backups: { backups: copies }, regionReportedAt }), { route: ROUTE });
	await expect.element(restoreButtons().first()).toBeEnabled();
	await expect.element(page.getByText(/Loco last heard from it/)).not.toBeInTheDocument();
});

for (const [when, response] of [
	["a backup was being made", { enabled: true, backups: { runningSince: timestampFromMs(0) } }],
	["none was made yet", { enabled: true, backups: {} }],
] as const) {
	test(`an offline region promises nothing where ${when}`, async () => {
		const regionReportedAt = timestampFromMs(Date.UTC(2026, 11, 31, 3));
		await renderResource(fixture({ ...response, regionReportedAt }, { offline: true }), { route: ROUTE });
		await expect.element(page.getByText(/Loco last heard from it on/)).toBeVisible();
		await expect.element(page.getByText(/being made|within a day/)).not.toBeInTheDocument();
	});
}

test("an offline region that never reported says only that the backups aren't known", async () => {
	await renderResource(fixture({ enabled: false }, { offline: true }), { route: ROUTE });
	const unknown = "The region hasn't reported yet, so this volume's backups aren't known.";
	await expect.element(page.getByText(unknown, { exact: true })).toBeVisible();
	await expect.element(page.getByText(/makes no|Loco last heard/)).not.toBeInTheDocument();
});

test("an offline region says when Loco last heard from it", async () => {
	const regionReportedAt = timestampFromMs(Date.UTC(2026, 11, 31, 3));
	await renderResource(fixture({ enabled: true, backups: { backups: copies }, regionReportedAt }, { offline: true }), {
		route: ROUTE,
	});
	await expect.element(page.getByText(/Loco last heard from it on/)).toBeVisible();
	await expect.element(restoreButtons().first()).toBeDisabled();
	await expect.element(restoreButtons().first()).toHaveAttribute("title", "Offline");
});

test("a failed read shows one banner that retries", async () => {
	const result = fixture();
	let failing = true;
	result.api.on(ResourceService, {
		listVolumeBackups: () => {
			if (failing) throw new ConnectError("unavailable", Code.Unavailable);
			return { enabled: true, backups: { backups: copies } };
		},
	});
	await renderResource(result, { route: ROUTE });
	await expect.element(page.getByRole("alert")).toMatchTextContent("Couldn’t load backups");
	failing = false;
	await page.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(restoreButtons()).toHaveLength(2);
});

test("a volume being deleted keeps its backups and says they go with it", async () => {
	await renderResource(fixture(undefined, { deleting: true }), { route: ROUTE });
	await expect.element(restoreButtons().first()).toBeEnabled();
	await expect.element(page.getByText(/^Loco removes its files and backups on /)).toBeVisible();
});

test("a volume without backups is deleted without mention of them", async () => {
	await renderResource(fixture({ enabled: true, backups: {} }, { deleting: true }), { route: ROUTE });
	await expect.element(page.getByText(/^Loco removes its files on /)).toBeVisible();
});

test("restoring creates a volume from the chosen backup and opens it", async () => {
	const result = fixture();
	const { router } = await renderResource(result, { route: ROUTE });
	await restoreButtons().first().click();
	await expect.element(dialog().getByRole("textbox", { name: "Size" })).toHaveValue("10");
	await expect.element(createButton()).toBeDisabled();
	await dialog().getByRole("textbox", { name: "Name" }).fill("pgdata-2");
	await dialog().getByRole("textbox", { name: "Size" }).fill("9");
	await expect
		.element(page.getByText("Enter at least 10 GiB, the size of the volume this backup came from."))
		.toBeVisible();
	await expect.element(createButton()).toBeDisabled();
	await dialog().getByRole("textbox", { name: "Size" }).fill("20");
	await createButton().click();
	await expect.poll(() => result.api.requests(ResourceService, "createResource")).toHaveLength(1);
	expect(result.api.requests(ResourceService, "createResource")[0]).toMatchObject({
		name: "pgdata-2",
		environmentId: "env-1",
		type: ResourceType.VOLUME,
		spec: {
			spec: {
				case: "volume",
				value: { region: "us-va-1", sizeGib: 20, restoreFrom: { volumeId: "res-1", backupId: NEW } },
			},
		},
	});
	await expect.poll(() => router.state.location.pathname).toBe("/org/org-1/wks/ws-1/resource/res-9");
});

test("a refused restore says why in the dialog", async () => {
	const result = fixture();
	result.api.on(ResourceService, {
		createResource: () => {
			throw new ConnectError("the region has no room for a volume", Code.FailedPrecondition);
		},
	});
	await renderResource(result, { route: ROUTE });
	await restoreButtons().first().click();
	await dialog().getByRole("textbox", { name: "Name" }).fill("pgdata-2");
	await createButton().click();
	await expect.element(dialog().getByRole("alert")).toMatchTextContent("no room for a volume");
	const reads = result.api.requests(ResourceService, "listVolumeBackups").length;
	await dialog().getByRole("button", { name: "Cancel", exact: true }).click();
	await expect.poll(() => result.api.requests(ResourceService, "listVolumeBackups")).toHaveLength(reads + 1);
});

for (const [who, scopes, reason] of [
	["a reader", [{ entityType: EntityType.SYSTEM, scope: Scope.READ }], "Needs write access to this resource"],
	[
		"someone who can't create volumes",
		[
			{ entityType: EntityType.RESOURCE, entityId: "res-1", scope: Scope.WRITE },
			{ entityType: EntityType.WORKSPACE, entityId: "ws-1", scope: Scope.READ },
		],
		"Requires Write on the workspace",
	],
] as const) {
	test(`${who} sees why Restore is off`, async () => {
		await renderResource(fixture(), { route: ROUTE, scopes: [...scopes] });
		await expect.element(restoreButtons().first()).toBeDisabled();
		await expect.element(restoreButtons().first()).toHaveAttribute("title", reason);
	});
}

test("a volume being restored says its files are on the way", async () => {
	await renderResource(fixture(undefined, { restoring: true }), { route: ROUTE });
	await expect.element(page.getByText("Restoring files", { exact: true })).toBeVisible();
});

test("a failed restore shows why in place of the restoring notice", async () => {
	const result = fixture(undefined, { restoring: true });
	const source = volume("res-1", "pgdata", { restoring: true, failure: "the restore was refused" });
	result.api.on(ResourceService, { getResource: () => ({ resource: source }) });
	await renderResource(result, { route: ROUTE });
	await expect.element(page.getByText("the restore was refused", { exact: true })).toBeVisible();
	await expect.element(page.getByText("Restoring files", { exact: true })).not.toBeInTheDocument();
});

test("the restoring notice goes away once the volume is restored", async () => {
	holdIntervals();
	const result = fixture();
	let restoring = true;
	result.api.on(ResourceService, {
		getResource: () => ({ resource: volume("res-1", "pgdata", { restoring }) }),
	});
	await renderResource(result, { route: ROUTE });
	const notice = page.getByText("Restoring files", { exact: true });
	await expect.element(notice).toBeVisible();
	restoring = false;
	await vi.advanceTimersByTimeAsync(REFRESH_MS);
	await expect.element(notice).not.toBeInTheDocument();
});

test("a failed region read is named and leaves the backups listed", async () => {
	const result = fixture();
	result.api.on(ResourceService, {
		listRegions: () => {
			throw new ConnectError("unavailable", Code.Unavailable);
		},
	});
	await renderResource(result, { route: ROUTE });
	await expect.element(page.getByRole("alert")).toMatchTextContent("Couldn’t load the region’s status");
	await expect.element(restoreButtons()).toHaveLength(2);
});

for (const [when, response, says] of [
	["has backups", { enabled: true, backups: { backups: copies } }, true],
	["has none", { enabled: true, backups: {} }, false],
	["never had any", { enabled: false, regionReportedAt: timestampFromMs(0) }, false],
] as const) {
	test(`deleting a volume that ${when} ${says ? "says its backups go too" : "doesn't mention backups"}`, async () => {
		await renderResource(fixture(response), { route: ROUTE });
		await page.getByRole("button", { name: "More actions", exact: true }).click();
		await page.getByRole("menuitem", { name: "Delete volume", exact: true }).click();
		const ask = page.getByRole("alertdialog");
		await expect.element(ask.getByText(/you can restore the volume until then/)).toBeVisible();
		if (says) await expect.element(ask.getByText(/Then its backups are deleted too/)).toBeVisible();
		else await expect.element(ask.getByText(/backups/)).not.toBeInTheDocument();
	});
}
