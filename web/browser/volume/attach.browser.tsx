import { create, type MessageInitShape } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test, vi } from "vitest";
import { page } from "vitest/browser";
import { BadRequestSchema } from "@gen/google/rpc/error_details_pb";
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
import { WEST, field, renderSettings, settingsFixture } from "../settings/settings-fixture";

const VOLUME_REGION = "us-va-1";
const OTHER_REGION = "eu-west-1";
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
		updateResource: ({ run, regions, job }) => {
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

async function fillAttach() {
	await page.getByRole("button", { name: "Attach a volume", exact: true }).click();
	await page
		.getByRole("form", { name: "Attach a volume" })
		.getByRole("button", { name: "Volume", exact: true })
		.click();
	await page.getByRole("option", { name: /pgdata/ }).click();
	await field("Folder").fill("/var/lib/postgresql");
	await field("Runs as user").fill("999");
	await page.getByRole("button", { name: "Attach volume", exact: true }).click();
	expect(page.getByRole("alertdialog").elements()).toHaveLength(1);
}

const confirmMove = async () => {
	await page.getByRole("button", { name: "Move and attach", exact: true }).click();
};

test("attaching a volume in another region moves the service and saves the volume in one request", async () => {
	const fixture = await renderSettings(attachFixture(), "compute");
	await fillAttach();
	expect(updates(fixture)).toHaveLength(0);
	await expect.element(page.getByText(`It stops running in ${WEST}.`, { exact: false })).toBeVisible();
	await confirmMove();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]).toMatchObject({
		revision: 7n,
		regions: { targets: { [VOLUME_REGION]: { enabled: true, minReplicas: 1, maxReplicas: 1, memory: "4Gi" } } },
		runRevision: 3n,
		run: { env: { LOG_LEVEL: "info" }, volume: { volumeId: "res-vol", path: "/var/lib/postgresql", user: 999n } },
	});
});

test("a job moved by an attach keeps its schedule and pause, checked against its revision", async () => {
	const fixture = await renderSettings(attachFixture(ResourceType.JOB), "compute");
	await fillAttach();
	await confirmMove();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]).toMatchObject({
		revision: 7n,
		runRevision: 3n,
		job: {
			schedule: "0 3 * * *",
			timeZone: "Europe/Paris",
			paused: true,
			retries: 2,
			regions: { [VOLUME_REGION]: { enabled: true, cpu: "2", memory: "4Gi" } },
		},
	});
	expect(Object.keys(updates(fixture)[0]?.job?.regions ?? {})).toEqual([VOLUME_REGION]);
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
	await confirmMove();
	await expect.element(page.getByText("The image hides this folder.", { exact: true })).toBeVisible();
	await expect.element(page.getByText("invalid volume", { exact: false })).not.toBeInTheDocument();
	expect(updates(fixture)).toHaveLength(1);
});

test("a refused attach of a new volume says it was created and offers it", async () => {
	const fixture = attachFixture();
	const pgdata = fixture.volume;
	const listed = [fixture.state.resource];
	fixture.api.on(ResourceService, {
		listRegions: () => ({
			regions: [{ region: VOLUME_REGION, availability: RegionAvailability.AVAILABLE, volumes: true }],
		}),
		listWorkspaceResources: () => ({ resources: listed }),
		getResource: ({ key }) => ({
			resource: key.value === fixture.state.resource.id ? fixture.state.resource : undefined,
		}),
		createResource: () => {
			listed.push(pgdata);
			return { resourceId: pgdata.id };
		},
		updateResource: () => {
			throw new ConnectError("the service changed", Code.Aborted);
		},
	});
	await renderSettings(fixture, "compute");
	await page.getByRole("button", { name: "Attach a volume", exact: true }).click();
	await expect.element(field("Name")).toHaveValue(DEFAULT_NAME);
	await page
		.getByRole("form", { name: "Attach a volume" })
		.getByRole("button", { name: new RegExp(VOLUME_REGION) })
		.click();
	await field("Size").fill("5");
	await field("Folder").fill("/data");
	await page.getByRole("button", { name: "Attach volume", exact: true }).click();
	await confirmMove();
	await expect.element(page.getByText("was created and isn't attached", { exact: false })).toBeVisible();
	expect(fixture.api.requests(ResourceService, "createResource")[0]).toMatchObject({ name: DEFAULT_NAME });
	await expect
		.element(page.getByRole("button", { name: "Existing volume", exact: true }))
		.toHaveAttribute("aria-pressed", "true");
});

test("a new volume's form stays busy from the create to the attach", async () => {
	const fixture = attachFixture();
	let created = false;
	let list = () => {};
	fixture.api.on(ResourceService, {
		listRegions: () => ({
			regions: [{ region: VOLUME_REGION, availability: RegionAvailability.AVAILABLE, volumes: true }],
		}),
		listWorkspaceResources: async () => {
			if (created)
				await new Promise<void>((resolve) => {
					list = resolve;
				});
			return { resources: [fixture.state.resource] };
		},
		createResource: () => {
			created = true;
			return { resourceId: fixture.volume.id };
		},
		updateResource: () => ({}),
	});
	await renderSettings(fixture, "compute");
	await page.getByRole("button", { name: "Attach a volume", exact: true }).click();
	await page.getByRole("button", { name: "New volume", exact: true }).click();
	await field("Name").fill("cache");
	await page
		.getByRole("form", { name: "Attach a volume" })
		.getByRole("button", { name: new RegExp(VOLUME_REGION) })
		.click();
	await field("Size").fill("5");
	await field("Folder").fill("/data");
	await page.getByRole("button", { name: "Attach volume", exact: true }).click();
	await confirmMove();
	const submit = page.getByRole("button", { name: "Attach volume", exact: true });
	await expect.poll(() => fixture.api.requests(ResourceService, "createResource")).toHaveLength(1);
	await expect.element(submit).toBeDisabled();
	list();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
});

test("changing to a volume in another region says the files stay and scales in the same request", async () => {
	const fixture = attachFixture();
	fixture.state.resource.environments[0]!.run!.volume = create(RunSettingsSchema, {
		volume: { volumeId: "res-vol", path: "/data" },
	}).volume;
	const far = create(ResourceSchema, {
		id: "far",
		name: "far",
		type: ResourceType.VOLUME,
		environments: [{ environmentId: "env-1", spec: { spec: { case: "volume", value: { region: WEST, sizeGib: 1 } } } }],
	});
	fixture.api.on(ResourceService, { listWorkspaceResources: () => ({ resources: [fixture.volume, far] }) });
	await renderSettings(fixture, "compute");
	await page.getByRole("button", { name: "Change", exact: true }).click();
	const form = page.getByRole("form", { name: "Attach a volume" });
	await form.getByRole("button", { name: "Volume", exact: true }).click();
	await page.getByRole("option", { name: /far/ }).click();
	await expect.element(form.getByText("Nothing is copied to the other volume.", { exact: false })).toBeVisible();
	await page.getByRole("button", { name: "Save volume", exact: true }).click();
	await page.getByRole("alertdialog").getByRole("button", { name: "Save volume", exact: true }).click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]?.run?.volume?.volumeId).toBe("far");
	expect(updates(fixture)[0]?.regions?.targets).toMatchObject({ [WEST]: { minReplicas: 1, maxReplicas: 1 } });
	expect(fixture.api.requests(ResourceService, "listWorkspaceResources").map((r) => r.type)).toContain(
		ResourceType.VOLUME,
	);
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

test("changing the folder of a service that already fits its volume sends no regions", async () => {
	const fixture = attachedFixture();
	place(fixture, { [VOLUME_REGION]: target({ minReplicas: 1, maxReplicas: 1, scalers: { enabled: false } }) });
	await renderSettings(fixture, "compute");
	await page.getByRole("button", { name: "Change", exact: true }).click();
	await field("Folder").fill("/srv/data");
	await page.getByRole("button", { name: "Save volume", exact: true }).click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]?.regions).toBeUndefined();
	expect(updates(fixture)[0]?.run?.volume?.path).toBe("/srv/data");
});

test("a service already in the volume's region only is asked about its replicas, not a move", async () => {
	const fixture = attachFixture();
	place(fixture, { [VOLUME_REGION]: target({ minReplicas: 3, maxReplicas: 3 }) });
	await renderSettings(fixture, "compute");
	await fillAttach();
	const dialog = page.getByRole("alertdialog");
	await expect.element(dialog.getByRole("heading", { name: /^Run .+ as one replica\?$/ })).toBeVisible();
	await expect.element(dialog.getByText(`keeps it in ${VOLUME_REGION}`, { exact: false })).toBeVisible();
	await dialog.getByRole("button", { name: "Attach volume", exact: true }).click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]?.regions?.targets).toMatchObject({
		[VOLUME_REGION]: { minReplicas: 1, maxReplicas: 1 },
	});
});

test("a new volume has no name filled in when the default one is taken", async () => {
	const fixture = attachFixture();
	fixture.volume.name = DEFAULT_NAME;
	fixture.volume.slug = DEFAULT_NAME;
	fixture.api.on(ResourceService, {
		getResource: ({ key }) => ({ resource: key.case === "slugKey" ? fixture.volume : fixture.state.resource }),
	});
	await renderSettings(fixture, "compute");
	await page.getByRole("button", { name: "Attach a volume", exact: true }).click();
	await page.getByRole("button", { name: "New volume", exact: true }).click();
	await expect.element(field("Name")).toHaveValue("");
	await expect.element(page.getByText("already exists in this workspace", { exact: false })).not.toBeInTheDocument();
});

async function submitNewVolume() {
	await page.getByRole("button", { name: "Attach a volume", exact: true }).click();
	await page.getByRole("button", { name: "New volume", exact: true }).click();
	await field("Name").fill("cache");
	await field("Size").fill("5");
	await field("Folder").fill("/data");
	await page.getByRole("button", { name: "Attach volume", exact: true }).click();
}

test("a new volume is not offered a region the region list doesn't hold, and the form asks for one", async () => {
	const fixture = attachFixture();
	fixture.api.on(ResourceService, { listRegions: healthy(VOLUME_REGION) });
	await renderSettings(fixture, "compute");
	await submitNewVolume();
	await expect.element(page.getByText("Pick a region.")).toBeVisible();
	await expect
		.element(page.getByRole("button", { name: `Store in ${VOLUME_REGION}` }))
		.toHaveAttribute("aria-pressed", "false");
	await expect.element(page.getByRole("button", { name: `Store in ${WEST}` })).not.toBeInTheDocument();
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
	await page.getByRole("button", { name: "Attach a volume", exact: true }).click();
	await page.getByRole("button", { name: "New volume", exact: true }).click();
	await page.getByRole("button", { name: `Store in ${VOLUME_REGION}` }).click();
	await expect
		.element(page.getByText("This region makes no backups, so you have to back the data up yourself.", { exact: true }))
		.toBeVisible();
	await page.getByRole("button", { name: `Store in ${WEST}` }).click();
	await expect.element(page.getByText("This region backs up volumes once a day.", { exact: true })).toBeVisible();
});

test("a new volume says nothing about backups when the regions can't be read", async () => {
	const fixture = attachFixture();
	fixture.api.on(ResourceService, {
		listRegions: () => {
			throw new ConnectError("unavailable", Code.Unavailable);
		},
	});
	await renderSettings(fixture, "compute");
	await page.getByRole("button", { name: "Attach a volume", exact: true }).click();
	await page.getByRole("button", { name: "New volume", exact: true }).click();
	await expect.element(page.getByText("Couldn’t load the regions", { exact: true })).toBeVisible();
	await expect.element(page.getByText(/This region (backs up|makes no backups)/)).not.toBeInTheDocument();
});

test("a new volume where no cluster serves the environment is explained", async () => {
	const fixture = attachFixture();
	fixture.api.on(ResourceService, { listRegions: healthy() });
	await renderSettings(fixture, "compute");
	await submitNewVolume();
	await expect.element(page.getByText("No cluster serves Production yet.")).toBeVisible();
	await expect.element(page.getByText("Pick a region.")).not.toBeInTheDocument();
	expect(fixture.api.requests(ResourceService, "createResource")).toHaveLength(0);
});

test("attaching to a stopped service leaves it stopped", async () => {
	const fixture = attachFixture();
	place(fixture, { [WEST]: target({ enabled: false }) });
	await renderSettings(fixture, "compute");
	await page.getByRole("button", { name: "Attach a volume", exact: true }).click();
	await page
		.getByRole("form", { name: "Attach a volume" })
		.getByRole("button", { name: "Volume", exact: true })
		.click();
	await page.getByRole("option", { name: /pgdata/ }).click();
	await field("Folder").fill("/data");
	await page.getByRole("button", { name: "Attach volume", exact: true }).click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]?.regions).toBeUndefined();
});

test("attaching says it drops unsaved region edits, and drops them", async () => {
	const fixture = attachFixture();
	fixture.api.on(ResourceService, {
		listRegions: healthy(WEST, VOLUME_REGION, OTHER_REGION),
	});
	await renderSettings(fixture, "compute");
	await page.getByRole("button", { name: `Run in ${OTHER_REGION}`, exact: true }).click();
	await expect.element(page.getByRole("button", { name: "Save & redeploy", exact: true })).toBeVisible();
	await fillAttach();
	await expect
		.element(page.getByText("Saving this volume discards your unsaved region and scaling changes.", { exact: true }))
		.toBeInTheDocument();
	await confirmMove();
	await expect.element(page.getByRole("button", { name: "Save & redeploy", exact: true })).not.toBeInTheDocument();
});

test("saving the page's other settings keeps what is typed in the attach form", async () => {
	const fixture = attachFixture();
	let finish = () => {};
	const saved = new Promise<void>((resolve) => {
		finish = resolve;
	});
	fixture.api.on(ResourceService, {
		updateResource: async () => {
			await saved;
			return {};
		},
		listRegions: healthy(WEST, VOLUME_REGION),
	});
	await renderSettings(fixture, "compute");
	await page.getByRole("button", { name: "Attach a volume", exact: true }).click();
	await field("Folder").fill("/srv/data");
	await page.getByRole("button", { name: `Run in ${VOLUME_REGION}`, exact: true }).click();
	await page.getByRole("button", { name: "Save & redeploy", exact: true }).click();
	await expect.element(field("Folder")).toBeDisabled();
	await expect.element(field("Folder")).toHaveValue("/srv/data");
	finish();
	await expect.element(field("Folder")).toBeEnabled();
	await expect.element(field("Folder")).toHaveValue("/srv/data");
});

test.each([
	["service", ResourceType.SERVICE],
	["job", ResourceType.JOB],
])("an attached volume locks a %s's regions", async (_, type) => {
	const fixture = attachedFixture(type);
	fixture.api.on(ResourceService, { listRegions: healthy(WEST, VOLUME_REGION) });
	await renderSettings(fixture, "compute");
	await expect.element(page.getByRole("link", { name: "pgdata", exact: true })).toBeVisible();
	await expect.element(page.getByRole("button", { name: new RegExp(VOLUME_REGION) })).toBeDisabled();
});

test("an attached volume locks a service's scaling", async () => {
	await renderSettings(attachedFixture(), "compute");
	await expect.element(page.getByRole("switch", { name: "Autoscaling", exact: true })).toBeDisabled();
});

test("detaching saves the run settings without the volume", async () => {
	const fixture = await renderSettings(attachedFixture(), "compute");
	await expect.element(page.getByRole("link", { name: "pgdata", exact: true })).toBeVisible();
	await page.getByRole("button", { name: "Detach", exact: true }).click();
	await page.getByRole("alertdialog").getByRole("button", { name: "Detach", exact: true }).click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]?.run?.volume).toBeUndefined();
	expect(updates(fixture)[0]?.run?.env).toEqual({ LOG_LEVEL: "info" });
});

test("a service's volume section says its volume is being restored until it is", async () => {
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

test("a service's volume section says when restoring its volume failed", async () => {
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
		await expect.element(page.getByText("No volume.")).toBeVisible();
		await expect.element(page.getByText(WARNING)).not.toBeInTheDocument();
		await fillAttach();
		await confirmMove();
		await expect.element(page.getByRole("region", { name: "Volume" }).getByText(WARNING)).toBeVisible();
		await page.getByRole("button", { name: "Detach", exact: true }).click();
		await page.getByRole("alertdialog").getByRole("button", { name: "Detach", exact: true }).click();
		await expect.element(page.getByText(WARNING)).not.toBeInTheDocument();
	},
);

test("the volume's warning shows under the image, where settings open", async () => {
	const fixture = attachFixture();
	fixture.state.resource.environments[0]!.volumeWarnings = [WARNING];
	await renderSettings(fixture);
	await expect.element(page.getByRole("region", { name: "Deploy from" }).getByText(WARNING)).toBeVisible();
});
