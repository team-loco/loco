import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import {
	ListVolumeBackupsResponseSchema,
	RegionAvailability,
	ResourceSchema,
	ResourceService,
	ResourceStatus,
	ResourceType,
} from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope } from "@gen/loco/token/v1/token_pb";
import { NEEDS_WRITE } from "@/hooks/useMyScopes";
import { REQUESTED_REFRESH_MS } from "@/hooks/useVolumeBackups";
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

const rows = () => page.getByRole("list", { name: "Backups" }).getByRole("listitem");
const row = (index: number) => rows().nth(index).getByRole("button");
const forkButton = () => page.getByRole("button", { name: "Fork a volume from this backup", exact: true });
const core = () => page.getByRole("slider", { name: "Backup" });
const dialog = () => page.getByRole("dialog", { name: "Fork a volume from a backup" });
const createButton = () => dialog().getByRole("button", { name: "Create volume", exact: true });

test("backups are listed newest first with their short id, time to the second and size", async () => {
	await renderResource(fixture(), { route: ROUTE });
	await expect.element(rows()).toHaveLength(2);
	await expect.element(rows().nth(0)).toMatchTextContent(/:00:00.*bbbbbbbb.*2 GiB/);
	await expect.element(rows().nth(1)).toMatchTextContent(/:00:00.*aaaaaaaa.*1 GiB/);
	await expect.element(row(0)).toHaveAttribute("aria-current", "true");
});

test("a backup is picked from its row or with the arrow keys, and its facts follow", async () => {
	await renderResource(fixture(), { route: ROUTE });
	const held = (gib: string) => page.getByRole("definition").filter({ hasText: new RegExp(`^${gib}$`) });
	await expect.element(held("2 GiB")).toBeVisible();
	await row(1).click();
	await expect.element(row(1)).toHaveAttribute("aria-current", "true");
	await expect.element(held("1 GiB")).toBeVisible();
	core().element().focus();
	await userEvent.keyboard("{ArrowUp}");
	await expect.element(row(0)).toHaveAttribute("aria-current", "true");
	await userEvent.keyboard("{ArrowDown}");
	await expect.element(row(1)).toHaveAttribute("aria-current", "true");
});

test("pressing on the core picks the backup at that level", async () => {
	await renderResource(fixture(), { route: ROUTE });
	await expect.element(core()).toBeVisible();
	const box = core().element().getBoundingClientRect();
	await core().click({ position: { x: box.width / 2, y: box.height - 20 } });
	await expect.element(row(1)).toHaveAttribute("aria-current", "true");
	await core().click({ position: { x: box.width / 2, y: 60 } });
	await expect.element(row(0)).toHaveAttribute("aria-current", "true");
});

test("the picked backup's id is copied whole", async () => {
	const copied = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	await renderResource(fixture(), { route: ROUTE });
	await page.getByTitle("Copy the backup ID").click();
	expect(copied).toHaveBeenCalledWith(NEW);
});

for (const [when, response, note] of [
	["the region makes none", { enabled: false, backups: {} }, "This region makes no backups."],
	[
		"none is made yet",
		{ enabled: true, backups: {} },
		"No backups yet. Loco makes the first one within a day after the volume gets its first files.",
	],
	["the region never reported", { enabled: true }, "The region hasn't reported this volume's backups yet."],
	[
		"a region never heard from has backups off",
		{ enabled: false },
		"The region hasn't reported this volume's backups yet.",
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
		await expect.element(page.getByRole("list", { name: "Backups" })).not.toBeInTheDocument();
	});
}

test("backups of a region without backup storage stay listed and say why they can't be restored", async () => {
	await renderResource(fixture({ enabled: false, backups: { backups: copies } }), { route: ROUTE });
	await expect.element(page.getByText("This region makes no new backups.", { exact: true })).toBeVisible();
	await expect.element(forkButton()).toBeDisabled();
	await expect.element(forkButton()).toHaveAttribute("title", "This region can’t restore backups");
});

test("a failed backup shows why and when, and keeps the list", async () => {
	const failure = { failedAt: timestampFromMs(Date.UTC(2027, 0, 1, 2)), reason: "the store refused the upload" };
	await renderResource(fixture({ enabled: true, backups: { backups: copies, failure } }), { route: ROUTE });
	await expect.element(page.getByText("The last backup failed", { exact: true })).toBeVisible();
	await expect.element(page.getByText("the store refused the upload", { exact: true })).toBeVisible();
	await expect.element(page.getByText(/^It failed on /)).toBeVisible();
	await expect.element(rows()).toHaveLength(2);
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
	await expect.element(rows()).toHaveLength(2);
	await expect.element(page.getByRole("alert")).not.toBeInTheDocument();
	expect(result.api.requests(ResourceService, "listRegions")).toHaveLength(0);
});

test("a region that is online has no offline line", async () => {
	const regionReportedAt = timestampFromMs(Date.UTC(2026, 11, 31, 3));
	await renderResource(fixture({ enabled: true, backups: { backups: copies }, regionReportedAt }), { route: ROUTE });
	await expect.element(forkButton()).toBeEnabled();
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

test("an offline region that reported and has no backups says it makes none", async () => {
	const regionReportedAt = timestampFromMs(Date.UTC(2026, 11, 31, 3));
	await renderResource(fixture({ enabled: false, regionReportedAt }, { offline: true }), { route: ROUTE });
	await expect.element(page.getByText("This region makes no backups.", { exact: true })).toBeVisible();
});

test("an offline region says when Loco last heard from it", async () => {
	const regionReportedAt = timestampFromMs(Date.UTC(2026, 11, 31, 3));
	await renderResource(fixture({ enabled: true, backups: { backups: copies }, regionReportedAt }, { offline: true }), {
		route: ROUTE,
	});
	await expect.element(page.getByText(/Loco last heard from it on/)).toBeVisible();
	await expect.element(forkButton()).toBeDisabled();
	await expect.element(forkButton()).toHaveAttribute("title", "Offline");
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
	await expect.element(rows()).toHaveLength(2);
});

test("a volume being deleted keeps its backups and says they go with it", async () => {
	await renderResource(fixture(undefined, { deleting: true }), { route: ROUTE });
	await expect.element(forkButton()).toBeEnabled();
	await expect.element(page.getByText(/^Loco removes its files and backups on /)).toBeVisible();
});

test("a volume without backups is deleted without mention of them", async () => {
	await renderResource(fixture({ enabled: true, backups: {} }, { deleting: true }), { route: ROUTE });
	await expect.element(page.getByText(/^Loco removes its files on /)).toBeVisible();
});

test("forking creates a volume from the picked backup and opens it", async () => {
	const result = fixture();
	const { router } = await renderResource(result, { route: ROUTE });
	await row(1).click();
	await forkButton().click();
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
				value: { region: "us-va-1", sizeGib: 20, restoreFrom: { volumeId: "res-1", backupId: OLD } },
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
	await forkButton().click();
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
	test(`${who} sees why forking is off`, async () => {
		await renderResource(fixture(), { route: ROUTE, scopes: [...scopes] });
		await expect.element(forkButton()).toBeDisabled();
		await expect.element(forkButton()).toHaveAttribute("title", reason);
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
	await expect.element(rows()).toHaveLength(2);
});

for (const [when, response, says] of [
	["has backups", { enabled: true, backups: { backups: copies } }, true],
	["has none", { enabled: true, backups: {} }, false],
	["never had any", { enabled: false, regionReportedAt: timestampFromMs(0) }, false],
] as const) {
	test(`deleting a volume that ${when} ${says ? "says its backups go too" : "doesn't mention backups"}`, async () => {
		await renderResource(fixture(response), { route: ROUTE });
		await page.getByRole("button", { name: "Delete volume", exact: true }).click();
		const ask = page.getByRole("alertdialog");
		await expect.element(ask.getByText(/you can restore the volume until then/)).toBeVisible();
		if (says) await expect.element(ask.getByText(/Then its backups are deleted too/)).toBeVisible();
		else await expect.element(ask.getByText(/backups/)).not.toBeInTheDocument();
	});
}

const backUpNow = () => page.getByRole("button", { name: "Back up now", exact: true });

/** `count` daily backups but the newest, which someone asked for, oldest first. */
function many(count: number) {
	return Array.from({ length: count }, (_, i) => ({
		id: String(i).padStart(2, "0").repeat(32),
		createdAt: timestampFromMs(Date.UTC(2026, 11, 1 + i, 2)),
		sizeBytes: BigInt(GIB),
		manual: i === count - 1,
	}));
}

test("each backup says whether it is daily or manual", async () => {
	await renderResource(fixture({ enabled: true, backups: { backups: many(2) } }), { route: ROUTE });
	await expect.element(rows().nth(0)).toMatchTextContent("Manual");
	await expect.element(rows().nth(1)).toMatchTextContent("Daily");
});

test("a long list scrolls, and picking in the core brings the row into it", async () => {
	await renderResource(fixture({ enabled: true, backups: { backups: many(14) } }), { route: ROUTE });
	const list = page.getByRole("list", { name: "Backups" });
	await expect.element(rows()).toHaveLength(14);
	const scroller = list.element();
	expect(scroller.clientHeight).toBeLessThan(scroller.scrollHeight);
	core().element().focus();
	for (let i = 0; i < 12; i++) await userEvent.keyboard("{ArrowDown}");
	await expect.element(row(12)).toHaveAttribute("aria-current", "true");
	expect(scroller.scrollTop).toBeGreaterThan(0);
	const line = () => document.querySelector('[data-slot="core-line"]')?.getAttribute("stroke-dasharray");
	expect(line()).toBeNull();
	scroller.scrollTop = 0;
	await expect.poll(line).toBe("3 4");
});

test("Back up now asks the region, and waits while one is on its way", async () => {
	const result = fixture();
	let requested = false;
	result.api.on(ResourceService, {
		listVolumeBackups: () => ({
			enabled: true,
			backups: {},
			...(requested ? { requestedAt: timestampFromMs(Date.now()) } : {}),
		}),
		triggerVolumeBackup: () => {
			requested = true;
			return { requestedAt: timestampFromMs(Date.now()) };
		},
	});
	await renderResource(result, { route: ROUTE });
	await backUpNow().click();
	await expect.element(page.getByText("A manual backup is waiting to start.", { exact: true })).toBeVisible();
	await expect.element(backUpNow()).toBeDisabled();
	expect(result.api.requests(ResourceService, "triggerVolumeBackup")).toMatchObject([
		{ resourceId: "res-1", environmentId: "env-1" },
	]);
});

test("a requested backup that is being made says so", async () => {
	const backups = { backups: [], runningSince: timestampFromMs(Date.now()), runningManual: true };
	await renderResource(fixture({ enabled: true, backups, requestedAt: timestampFromMs(Date.now()) }), { route: ROUTE });
	await expect.element(page.getByText("A manual backup is being made.", { exact: true })).toBeVisible();
});

test("a refused backup shows the reason", async () => {
	const result = fixture();
	result.api.on(ResourceService, {
		triggerVolumeBackup: () => {
			throw new ConnectError("the volume has no disk yet", Code.FailedPrecondition);
		},
	});
	await renderResource(result, { route: ROUTE });
	await backUpNow().click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("The volume has no disk yet");
});

const offWith = async (reason: string) => {
	await expect.element(backUpNow()).toHaveAttribute("title", reason);
	await expect.element(backUpNow()).toBeDisabled();
};

test("Back up now is off in a region that makes no new backups", async () => {
	await renderResource(fixture({ enabled: false, backups: {} }), { route: ROUTE });
	await offWith("This region makes no new backups");
});

test("Back up now is off for a caller who can only read", async () => {
	await renderResource(fixture(), { route: ROUTE, scope: Scope.READ });
	await offWith(NEEDS_WRITE);
});

test("Back up now is off while the volume is being deleted", async () => {
	await renderResource(fixture(undefined, { deleting: true }), { route: ROUTE });
	await offWith("The volume is being deleted");
});

test("Back up now is off while the region is offline", async () => {
	await renderResource(fixture(undefined, { offline: true }), { route: ROUTE });
	await offWith("The region is offline");
});

for (const [title, response, options] of [
	["an offline region", { enabled: true, backups: {} }, { offline: true }],
	["a region with backups turned off", { enabled: false, backups: {} }, {}],
] as const) {
	test(`a manual backup still waits in ${title}, read once a minute`, async () => {
		holdIntervals();
		const result = fixture({ ...response, requestedAt: timestampFromMs(Date.now()) }, options);
		await renderResource(result, { route: ROUTE });
		await expect.element(page.getByText("A manual backup is waiting to start.", { exact: true })).toBeVisible();
		await offWith(response.enabled ? "The region is offline" : "This region makes no new backups");
		const reads = () => result.api.requests(ResourceService, "listVolumeBackups").length;
		const before = reads();
		await vi.advanceTimersByTimeAsync(REQUESTED_REFRESH_MS * 2);
		expect(reads()).toBe(before);
	});
}

test("the requested backup shows up a few seconds after it is made", async () => {
	holdIntervals();
	const result = fixture();
	let made = false;
	result.api.on(ResourceService, {
		listVolumeBackups: () =>
			made
				? { enabled: true, backups: { backups: many(1) } }
				: { enabled: true, backups: {}, requestedAt: timestampFromMs(Date.now()) },
	});
	await renderResource(result, { route: ROUTE });
	const note = page.getByText("A manual backup is waiting to start.", { exact: true });
	await expect.element(note).toBeVisible();
	made = true;
	await vi.advanceTimersByTimeAsync(REQUESTED_REFRESH_MS);
	await expect.element(note).not.toBeInTheDocument();
	await expect.element(rows().nth(0)).toMatchTextContent("Manual");
	await expect.element(backUpNow()).toBeEnabled();
});
