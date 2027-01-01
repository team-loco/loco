import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { BadRequestSchema } from "@gen/google/rpc/error_details_pb";
import {
	RegionAvailability,
	ResourceSchema,
	ResourceService,
	ResourceSpecSchema,
	ResourceType,
	RunSettingsSchema,
} from "@gen/loco/resource/v1/resource_pb";

import { WEST, field, renderSettings, settingsFixture } from "../settings/settings-fixture";

const VOLUME_REGION = "us-va-1";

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
	await field("Name").fill("scratch");
	await page
		.getByRole("form", { name: "Attach a volume" })
		.getByRole("button", { name: new RegExp(VOLUME_REGION) })
		.click();
	await field("Size").fill("5");
	await field("Folder").fill("/data");
	await page.getByRole("button", { name: "Attach volume", exact: true }).click();
	await confirmMove();
	await expect.element(page.getByText("was created and isn't attached", { exact: false })).toBeVisible();
	await expect
		.element(page.getByRole("button", { name: "Existing volume", exact: true }))
		.toHaveAttribute("aria-pressed", "true");
});

test("changing to a volume in another region says the files stay and moves in the same request", async () => {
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
	await confirmMove();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]?.run?.volume?.volumeId).toBe("far");
	expect(fixture.api.requests(ResourceService, "listWorkspaceResources").map((r) => r.type)).toContain(
		ResourceType.VOLUME,
	);
});

test("an attached volume fixes regions and scaling, and detaching saves the run settings without it", async () => {
	const fixture = attachFixture();
	fixture.state.resource.environments[0]!.run!.volume = create(RunSettingsSchema, {
		volume: { volumeId: "res-vol", path: "/data" },
	}).volume;
	await renderSettings(fixture, "compute");
	await expect.element(page.getByRole("link", { name: "pgdata", exact: true })).toBeVisible();
	await expect
		.element(page.getByText("A volume is attached, so the service runs as one replica", { exact: false }).first())
		.toBeVisible();
	await page.getByRole("button", { name: "Detach", exact: true }).click();
	await page.getByRole("alertdialog").getByRole("button", { name: "Detach", exact: true }).click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]?.run?.volume).toBeUndefined();
	expect(updates(fixture)[0]?.run?.env).toEqual({ LOG_LEVEL: "info" });
});
