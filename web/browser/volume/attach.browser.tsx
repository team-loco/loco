import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, onTestFinished, test, vi } from "vitest";
import { focusManager } from "@tanstack/react-query";
import { page } from "vitest/browser";
import { BadRequestSchema } from "@gen/google/rpc/error_details_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import {
	EnvironmentStatusSchema,
	RegionAvailability,
	RegionTargetSchema,
	ResourceSchema,
	ResourceService,
	ResourceSpecSchema,
	ResourceStatus,
	ResourceType,
	RunSettingsSchema,
	VolumeStateSchema,
	type RegionTarget,
} from "@gen/loco/resource/v1/resource_pb";
import { REFRESH_MS } from "@/pages/resource/model";

import { holdIntervals } from "../fixture";
import { WEST, field, renderResource, renderSettings, save, settingsFixture } from "../settings/settings-fixture";

const VOLUME_REGION = "us-va-1";
const DEFAULT_NAME = "web-volume";

/** A service in the west with a free volume in the east. */
function attachFixture(type = ResourceType.SERVICE) {
	const fixture = settingsFixture();
	const volume = create(ResourceSchema, {
		id: "res-vol",
		workspaceId: "ws-1",
		slug: "pgdata",
		name: "pgdata",
		type: ResourceType.VOLUME,
		environments: [
			{
				environmentId: "env-1",
				spec: { spec: { case: "volume", value: { region: VOLUME_REGION, sizeGib: 10 } } },
			},
		],
	});
	const { state } = fixture;
	state.resource.type = type;
	const environment = state.resource.environments[0]!;
	if (type === ResourceType.JOB)
		environment.spec = create(ResourceSpecSchema, {
			spec: { case: "job", value: { schedule: "0 3 * * *", timeZone: "Europe/Paris", paused: true, retries: 2 } },
		});
	environment.revision = 7n;
	const spec = environment.spec?.spec;
	if (spec?.case !== "service" && spec?.case !== "job") throw new Error("Missing spec");
	spec.value.regions = {
		[WEST]: {
			$typeName: "loco.resource.v1.RegionTarget",
			enabled: true,
			cpu: "2",
			memory: "4Gi",
			minReplicas: 3,
			maxReplicas: 3,
		},
	};
	environment.run = create(RunSettingsSchema, { env: { LOG_LEVEL: "info" } });
	environment.runRevision = 3n;
	fixture.api.on(ResourceService, {
		listWorkspaceResources: () => ({ resources: [state.resource, volume] }),
		getResource: ({ key }) => ({ resource: key.value === volume.id ? volume : state.resource }),
		updateResource: ({ run, regions, job, volumeSizeGib }) => {
			const disk = volume.environments[0]?.spec?.spec;
			if (volumeSizeGib !== undefined && disk?.case === "volume") disk.value.sizeGib = volumeSizeGib;
			if (run !== undefined) environment.run = run;
			if (regions !== undefined) spec.value.regions = regions.targets;
			if (job !== undefined) spec.value.regions = job.regions;
			return {};
		},
	});
	return { ...fixture, volume };
}

const updates = (fixture: Pick<ReturnType<typeof attachFixture>, "api">) =>
	fixture.api.requests(ResourceService, "updateResource");

const volumeRow = () => page.getByRole("region", { name: "Volume", exact: true });
const button = (name: string) => volumeRow().getByRole("button", { name, exact: true });
const saveBar = () =>
	page.getByText("With a volume, the resource is down briefly while it redeploys.", { exact: true });

async function pickExisting(name = "pgdata") {
	await button("Volume").click();
	await page.getByRole("option", { name: new RegExp(name) }).click();
}

async function fillAttach() {
	await button("Add volume").click();
	await pickExisting();
	await field("Folder").fill("/var/lib/postgresql");
	await field("Runs as user").fill("999");
}

test("adding a volume in another region shows the one region before saving, in one request", async () => {
	const fixture = await renderSettings(attachFixture(), "compute");
	await fillAttach();
	await expect.element(volumeRow().getByText(`Saving stops the service in ${WEST}.`)).toBeVisible();
	await expect
		.element(page.getByRole("region", { name: "Regions" }).getByText("One region while a volume is attached."))
		.toBeVisible();
	await expect
		.element(page.getByRole("button", { name: new RegExp(VOLUME_REGION) }))
		.toHaveAttribute("aria-pressed", "true");
	await expect.element(saveBar()).toBeVisible();
	expect(updates(fixture)).toHaveLength(0);
	await save().click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]).toMatchObject({
		revision: 7n,
		regions: { targets: { [VOLUME_REGION]: { enabled: true, minReplicas: 1, maxReplicas: 1, memory: "4Gi" } } },
		runRevision: 3n,
		run: { env: { LOG_LEVEL: "info" }, volume: { volumeId: "res-vol", path: "/var/lib/postgresql", user: 999n } },
	});
});

test("removing an unsaved volume restores the regions and leaves nothing to save", async () => {
	const fixture = await renderSettings(attachFixture(), "compute");
	await fillAttach();
	await button("Remove").click();
	await expect.element(page.getByRole("button", { name: "Save & redeploy" })).not.toBeInTheDocument();
	await expect.element(page.getByText("One region while a volume is attached.")).not.toBeInTheDocument();
	expect(updates(fixture)).toHaveLength(0);
});

test("a folder the API refuses is explained under Folder", async () => {
	const fixture = attachFixture();
	fixture.api.on(ResourceService, {
		updateResource: () => {
			throw new ConnectError("invalid volume", Code.InvalidArgument, undefined, [
				{
					desc: BadRequestSchema,
					value: create(BadRequestSchema, {
						fieldViolations: [{ field: "volume.path", description: "The image hides this folder." }],
					}),
				},
			]);
		},
	});
	await renderSettings(fixture, "compute");
	await fillAttach();
	await save().click();
	await expect.element(volumeRow().getByText("The image hides this folder.", { exact: true })).toBeVisible();
	await expect.element(page.getByText("invalid volume", { exact: false })).not.toBeInTheDocument();
	expect(updates(fixture)).toHaveLength(1);
});

test("a refused attach of a new volume says it was created and picks it", async () => {
	const fixture = attachFixture();
	const pgdata = fixture.volume;
	const listed = [fixture.state.resource];
	fixture.api.on(ResourceService, {
		listRegions: () => ({
			regions: [{ region: VOLUME_REGION, availability: RegionAvailability.AVAILABLE, volumes: true }],
		}),
		listWorkspaceResources: () => ({ resources: listed }),
		getResource: ({ key }) => {
			if (key.case !== "slugKey") return { resource: fixture.state.resource };
			if (!listed.includes(pgdata)) throw new ConnectError("resource not found", Code.NotFound);
			return { resource: pgdata };
		},
		createResource: () => {
			pgdata.name = DEFAULT_NAME;
			pgdata.slug = DEFAULT_NAME;
			listed.push(pgdata);
			return { resourceId: pgdata.id };
		},
		updateResource: () => {
			throw new ConnectError("the service changed", Code.Aborted);
		},
	});
	await renderSettings(fixture, "compute");
	await button("Add volume").click();
	await expect.element(field("Name")).toHaveValue(DEFAULT_NAME);
	await page.getByRole("button", { name: `Store in ${VOLUME_REGION}` }).click();
	await field("Size").fill("5");
	await field("Folder").fill("/data");
	await save().click();
	await expect.element(page.getByText("was created and isn't attached", { exact: false })).toBeVisible();
	expect(fixture.api.requests(ResourceService, "createResource")[0]).toMatchObject({
		name: DEFAULT_NAME,
		spec: { spec: { case: "volume", value: { region: VOLUME_REGION, sizeGib: 5 } } },
	});
	await expect.element(button("Existing volume")).toHaveAttribute("aria-pressed", "true");
	// Its name is taken, so another new volume needs one typed.
	await button("New volume").click();
	await expect.element(field("Name")).toHaveValue("");
});

test("a new volume's save stays busy from the create to the attach", async () => {
	const fixture = attachFixture();
	const { promise: created, resolve: finishCreate } = Promise.withResolvers<undefined>();
	const { promise: attached, resolve: finishAttach } = Promise.withResolvers<undefined>();
	fixture.api.on(ResourceService, {
		listRegions: () => ({
			regions: [{ region: VOLUME_REGION, availability: RegionAvailability.AVAILABLE, volumes: true }],
		}),
		listWorkspaceResources: () => ({ resources: [fixture.state.resource] }),
		createResource: async () => {
			await created;
			return { resourceId: fixture.volume.id };
		},
		updateResource: async () => {
			await attached;
			return {};
		},
	});
	await renderSettings(fixture, "compute");
	await button("Add volume").click();
	await page.getByRole("button", { name: `Store in ${VOLUME_REGION}` }).click();
	await field("Size").fill("5");
	await field("Folder").fill("/data");
	await save().click();
	const busy = page.getByRole("button", { name: "Saving…", exact: true });
	await expect.poll(() => fixture.api.requests(ResourceService, "createResource")).toHaveLength(1);
	await expect.element(busy).toBeDisabled();
	finishCreate(undefined);
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	await expect.element(busy).toBeDisabled();
	finishAttach(undefined);
	await expect.element(busy).not.toBeInTheDocument();
});

test("a new volume has no name filled in when the default one is taken", async () => {
	const fixture = attachFixture();
	fixture.volume.slug = DEFAULT_NAME;
	fixture.volume.name = DEFAULT_NAME;
	fixture.api.on(ResourceService, {
		getResource: ({ key }) => ({ resource: key.case === "slugKey" ? fixture.volume : fixture.state.resource }),
	});
	await renderSettings(fixture, "compute");
	await button("Add volume").click();
	await button("New volume").click();
	await expect.element(field("Name")).toHaveValue("");
	await expect.element(page.getByText("already exists in this workspace", { exact: false })).not.toBeInTheDocument();
});

const healthy =
	(...names: string[]) =>
	() => ({
		regions: names.map((region) => ({ region, healthStatus: "healthy", availability: RegionAvailability.AVAILABLE })),
	});

/** The fixture with `pgdata` attached to a service or job that runs once in the volume's region. */
function attachedFixture(type = ResourceType.SERVICE) {
	const fixture = attachFixture(type);
	const environment = fixture.state.resource.environments[0]!;
	environment.run!.volume = create(RunSettingsSchema, { volume: { volumeId: "res-vol", path: "/data" } }).volume;
	return fixture;
}

const target = (overrides: Omit<MessageInitShape<typeof RegionTargetSchema>, "$typeName"> = {}): RegionTarget =>
	create(RegionTargetSchema, { enabled: true, cpu: "1", memory: "1Gi", ...overrides });

function place(fixture: ReturnType<typeof attachFixture>, regions: Record<string, RegionTarget>) {
	const spec = fixture.state.resource.environments[0]!.spec?.spec;
	if (spec?.case !== "service") throw new Error("Missing spec");
	spec.value.regions = regions;
}

test("changing the folder of the attached volume sends no regions", async () => {
	const fixture = attachedFixture();
	place(fixture, { [VOLUME_REGION]: target({ minReplicas: 1, maxReplicas: 1, scalers: { enabled: false } }) });
	await renderSettings(fixture, "compute");
	await expect.element(field("Folder")).toHaveValue("/data");
	await field("Folder").fill("/srv/data");
	await save().click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]?.regions).toBeUndefined();
	expect(updates(fixture)[0]?.run?.volume?.path).toBe("/srv/data");
});

test("growing the attached volume resizes the volume only, and never shrinks it", async () => {
	const fixture = await renderSettings(attachedFixture(), "compute");
	await expect.element(field("Size")).toHaveValue("10");
	await field("Size").fill("5");
	await expect.element(page.getByText("A disk never shrinks. Enter at least 10 GiB.")).toBeVisible();
	await field("Size").fill("20");
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]).toMatchObject({ resourceId: "res-vol", volumeSizeGib: 20 });
});

test.each([
	["the organization's storage left", { maxVolumeSizeGib: 1024 }, "70 GiB"],
	["the limit for one volume", { maxVolumeSizeGib: 50 }, "50 GiB"],
])("the size field says the most the volume can be, from %s", async (_, limit, most) => {
	const fixture = attachedFixture();
	fixture.api.on(OrgService, {
		getOrgLimits: () => ({ limits: { limits: { volumeStorageGib: 100, ...limit }, volumeSizeGib: 40n } }),
	});
	await renderSettings(fixture, "compute");
	await expect
		.element(volumeRow().getByText(`The largest volume your organization can have is ${most}.`))
		.toBeVisible();
});

test("a new volume is not offered a region the region list doesn't hold, and the form asks for one", async () => {
	const fixture = attachFixture();
	fixture.api.on(ResourceService, { listRegions: healthy(VOLUME_REGION) });
	await renderSettings(fixture, "compute");
	await button("Add volume").click();
	await button("New volume").click();
	await field("Size").fill("5");
	await field("Folder").fill("/data");
	await save().click();
	await expect.element(page.getByText("Pick a region.")).toBeVisible();
	await expect
		.element(page.getByRole("button", { name: `Store in ${VOLUME_REGION}` }))
		.toHaveAttribute("aria-pressed", "false");
	expect(fixture.api.requests(ResourceService, "createResource")).toHaveLength(0);
	expect(updates(fixture)).toHaveLength(0);
});

test("a new volume says what the picked region does about backups", async () => {
	const fixture = attachFixture();
	const region = { availability: RegionAvailability.AVAILABLE, volumes: true };
	fixture.api.on(ResourceService, {
		listRegions: () => ({
			regions: [
				{ ...region, region: WEST, volumeBackups: true },
				{ ...region, region: VOLUME_REGION },
			],
		}),
	});
	await renderSettings(fixture, "compute");
	await button("Add volume").click();
	await button("New volume").click();
	await page.getByRole("button", { name: `Store in ${VOLUME_REGION}` }).click();
	await expect
		.element(page.getByText("This region makes no backups, so you have to back the data up yourself.", { exact: true }))
		.toBeVisible();
	await page.getByRole("button", { name: `Store in ${WEST}` }).click();
	await expect.element(page.getByText("This region backs up volumes once a day.", { exact: true })).toBeVisible();
});

test("a new volume where no cluster serves the environment is explained", async () => {
	const fixture = attachFixture();
	fixture.api.on(ResourceService, { listRegions: healthy() });
	await renderSettings(fixture, "compute");
	await button("Add volume").click();
	await button("New volume").click();
	await expect.element(page.getByText("No cluster serves Production yet.")).toBeVisible();
});

test("adding a volume to a stopped service leaves it stopped", async () => {
	const fixture = attachFixture();
	place(fixture, { [WEST]: target({ enabled: false }) });
	fixture.state.deployments = [];
	await renderSettings(fixture, "compute");
	await fillAttach();
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]?.regions).toBeUndefined();
});

test.each([
	["service", ResourceType.SERVICE],
	["job", ResourceType.JOB],
])("an attached volume locks a %s's regions", async (_, type) => {
	const fixture = attachedFixture(type);
	fixture.api.on(ResourceService, { listRegions: healthy(WEST, VOLUME_REGION) });
	await renderSettings(fixture, "compute");
	await expect.element(page.getByRole("link", { name: "Open volume", exact: true })).toBeVisible();
	await expect.element(page.getByRole("button", { name: new RegExp(VOLUME_REGION) })).toBeDisabled();
});

test("an attached volume locks a service's scaling", async () => {
	await renderSettings(attachedFixture(), "compute");
	await expect.element(page.getByRole("switch", { name: "Autoscaling", exact: true })).toBeDisabled();
	await expect.element(page.getByText("One replica while a volume is attached.")).toBeVisible();
});

test("detaching saves the run settings without the volume", async () => {
	const fixture = await renderSettings(attachedFixture(), "compute");
	await button("Detach volume").click();
	await expect
		.element(page.getByText("The service stops seeing its files, and a database starts empty.", { exact: false }))
		.toBeVisible();
	expect(updates(fixture)).toHaveLength(0);
	await save().click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]?.run?.volume).toBeUndefined();
	expect(updates(fixture)[0]?.run?.env).toEqual({ LOG_LEVEL: "info" });
});

test("a service's volume row says its volume is being restored until it is", async () => {
	holdIntervals();
	const fixture = attachedFixture();
	const environment = fixture.volume.environments[0]!;
	environment.volume = create(VolumeStateSchema, { restoring: true });
	await renderSettings(fixture, "compute");
	const notice = page.getByText("The volume's files are being restored.", { exact: false });
	await expect.element(notice).toBeVisible();
	environment.volume = create(VolumeStateSchema, {});
	await vi.advanceTimersByTimeAsync(REFRESH_MS);
	await expect.element(notice).not.toBeInTheDocument();
});

test("a service's volume row says when restoring its volume failed", async () => {
	const fixture = attachedFixture();
	fixture.volume.environments[0]!.volume = create(VolumeStateSchema, { restoring: true });
	fixture.volume.environmentStatuses = [
		create(EnvironmentStatusSchema, {
			environmentId: fixture.volume.environments[0]!.environmentId,
			status: ResourceStatus.UNAVAILABLE,
			regions: [
				{
					region: VOLUME_REGION,
					status: ResourceStatus.UNAVAILABLE,
					message: "Loco could not set up the disk.",
					detail: "the restore was refused",
				},
			],
		}),
	];
	await renderSettings(fixture, "compute");
	await expect.element(page.getByText(/^Restoring the volume's files failed/)).toBeVisible();
	await expect.element(page.getByText("the restore was refused", { exact: true })).toBeVisible();
	await expect.element(page.getByText(/files are being restored/)).not.toBeInTheDocument();
});

const WARNING =
	"The image stores files in /data, which is outside the volume at /var/lib/postgresql. Files in /data are deleted with the replica.";

test.each([ResourceType.SERVICE, ResourceType.JOB])(
	"the API's warning about the volume of type %s appears with it and goes with it",
	async (type) => {
		const fixture = attachFixture(type);
		const environment = fixture.state.resource.environments[0]!;
		fixture.api.on(ResourceService, {
			updateResource: ({ run }) => {
				if (run === undefined) return {};
				environment.run = run;
				environment.volumeWarnings = run.volume === undefined ? [] : [WARNING];
				return {};
			},
		});
		await renderSettings(fixture, "compute");
		await expect.element(button("Add volume")).toBeVisible();
		await expect.element(page.getByText(WARNING)).not.toBeInTheDocument();
		await fillAttach();
		await page.getByRole("button", { name: /^Save/ }).click();
		await expect.element(volumeRow().getByText(WARNING)).toBeVisible();
		await button("Detach volume").click();
		await page.getByRole("button", { name: /^Save/ }).click();
		await expect.element(page.getByText(WARNING)).not.toBeInTheDocument();
	},
);

test("the volume's warning shows under the image, where settings open", async () => {
	const fixture = attachFixture();
	fixture.state.resource.environments[0]!.volumeWarnings = [WARNING];
	await renderSettings(fixture);
	await expect.element(page.getByRole("region", { name: "Deploy from" }).getByText(WARNING)).toBeVisible();
});

test("the overview says how full the attached volume is and opens it", async () => {
	const fixture = attachedFixture();
	fixture.api.on(ResourceService, {
		listVolumeUsage: () => ({
			volumes: [{ resourceId: "res-vol", usedBytes: 6n * 2n ** 30n, capacityBytes: 10n * 2n ** 30n }],
		}),
	});
	await renderResource(fixture, { route: "/org/org-1/wks/ws-1/resource/res-1?env=production" });
	const line = page.getByRole("link", { name: /pgdata/ });
	await expect.element(line).toMatchTextContent("6 GiB of 10 GiB used");
	await expect.element(line).toMatchTextContent("/data");
	await expect.element(line).toHaveAttribute("href", expect.stringContaining("res-vol"));
});

test("a new volume's form holds while the save that created it is still attaching it", async () => {
	const fixture = attachFixture();
	const listed = [fixture.state.resource];
	const held = fixture.api.hold<never>();
	fixture.api.on(ResourceService, {
		listRegions: () => ({
			regions: [{ region: VOLUME_REGION, availability: RegionAvailability.AVAILABLE, volumes: true }],
		}),
		listWorkspaceResources: () => ({ resources: listed }),
		getResource: ({ key }) => {
			if (key.case !== "slugKey") return { resource: fixture.state.resource };
			if (!listed.includes(fixture.volume)) throw new ConnectError("resource not found", Code.NotFound);
			return { resource: fixture.volume };
		},
		createResource: () => {
			fixture.volume.name = DEFAULT_NAME;
			fixture.volume.slug = DEFAULT_NAME;
			listed.push(fixture.volume);
			return { resourceId: fixture.volume.id };
		},
		updateResource: async () => await held.response,
	});
	vi.useFakeTimers({ toFake: ["Date"] });
	onTestFinished(() => {
		vi.useRealTimers();
		focusManager.setFocused(undefined);
	});
	await renderSettings(fixture, "compute");
	await button("Add volume").click();
	await page.getByRole("button", { name: `Store in ${VOLUME_REGION}` }).click();
	await field("Size").fill("5");
	await field("Folder").fill("/data");
	await save().click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	await expect.poll(() => fixture.api.requests(ResourceService, "listWorkspaceResources").length).toBeGreaterThan(1);
	// Coming back to the tab reads the name lookup again, which finds the new volume.
	vi.setSystemTime(Date.now() + 3_600_000);
	const lookups = () =>
		fixture.api.requests(ResourceService, "getResource").filter(({ key }) => key.case === "slugKey").length;
	const before = lookups();
	focusManager.setFocused(false);
	focusManager.setFocused(true);
	await expect.poll(lookups).toBeGreaterThan(before);
	// The lookup's answer has no mark on the page when the name holds.
	await new Promise((resolve) => setTimeout(resolve, 500));
	await expect.element(field("Name")).toHaveValue(DEFAULT_NAME);
	await expect.element(page.getByText("Pick a volume.")).not.toBeInTheDocument();
	await expect.element(page.getByText("Enter a name", { exact: false })).not.toBeInTheDocument();
	await expect.element(page.getByText("already exists", { exact: false })).not.toBeInTheDocument();
});

/** The attach fixture with the free volume in the west, where the service or job runs. */
function westFixture(type = ResourceType.SERVICE) {
	const fixture = attachFixture(type);
	const disk = fixture.volume.environments[0]?.spec?.spec;
	if (disk?.case !== "volume") throw new Error("Missing volume spec");
	disk.value.region = WEST;
	fixture.api.on(ResourceService, { listRegions: healthy(WEST, VOLUME_REGION) });
	return fixture;
}

test("replicas raised before adding a volume are set back to one and not saved", async () => {
	const fixture = westFixture();
	place(fixture, { [WEST]: target({ minReplicas: 1, maxReplicas: 1 }) });
	await renderSettings(fixture, "compute");
	await page.getByRole("button", { name: "Increase replicas", exact: true }).click();
	await page.getByRole("button", { name: "Increase replicas", exact: true }).click();
	const replicas = page.getByRole("region", { name: "Scaling" });
	await expect.element(replicas.getByText("3", { exact: true })).toBeVisible();
	await fillAttach();
	await expect.element(replicas.getByText("1", { exact: true })).toBeVisible();
	await save().click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]?.regions).toBeUndefined();
	expect(updates(fixture)[0]?.run?.volume?.volumeId).toBe("res-vol");
});

test("a region added to a job before its volume is dropped from the save", async () => {
	const fixture = await renderSettings(westFixture(ResourceType.JOB), "compute");
	const east = page.getByRole("button", { name: new RegExp(VOLUME_REGION) });
	await east.click();
	await expect.element(east).toHaveAttribute("aria-pressed", "true");
	await fillAttach();
	await expect.element(east).toHaveAttribute("aria-pressed", "false");
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]?.job).toBeUndefined();
	expect(updates(fixture)[0]?.run?.volume?.volumeId).toBe("res-vol");
});

test("attaching a volume in another region to a job moves it there", async () => {
	const fixture = await renderSettings(attachFixture(ResourceType.JOB), "compute");
	await fillAttach();
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]).toMatchObject({
		revision: 7n,
		job: { regions: { [VOLUME_REGION]: { enabled: true } } },
		runRevision: 3n,
		run: { volume: { volumeId: "res-vol", path: "/var/lib/postgresql", user: 999n } },
	});
	expect(Object.keys(updates(fixture)[0]?.job?.regions ?? {})).toEqual([VOLUME_REGION]);
});

test("a job's grown volume shows its new size", async () => {
	await renderSettings(attachedFixture(ResourceType.JOB), "compute");
	await field("Size").fill("20");
	await page.getByRole("button", { name: "Save", exact: true }).click();
	await expect.element(page.getByRole("button", { name: "Save", exact: true })).not.toBeInTheDocument();
	await expect.element(field("Size")).toHaveValue("20");
});
