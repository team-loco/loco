import { create } from "@bufbuild/protobuf";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { ResourceSchema, ResourceService, ResourceType, RunSettingsSchema } from "@gen/loco/resource/v1/resource_pb";

import { WEST, field, renderSettings, settingsFixture } from "../settings/settings-fixture";

const VOLUME_REGION = "us-va-1";

/** A service in the west with a free volume in the east. */
function attachFixture() {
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
	state.resource.type = ResourceType.SERVICE;
	const environment = state.resource.environments[0]!;
	const service = environment.spec?.spec;
	if (service?.case !== "service") throw new Error("Missing service");
	service.value.regions = {
		[WEST]: {
			$typeName: "loco.resource.v1.RegionTarget",
			enabled: true,
			cpu: "100m",
			memory: "128Mi",
			minReplicas: 3,
			maxReplicas: 3,
		},
	};
	environment.run = create(RunSettingsSchema, { env: { LOG_LEVEL: "info" } });
	environment.runRevision = 3n;
	fixture.api.on(ResourceService, {
		listWorkspaceResources: () => ({ resources: [state.resource, volume] }),
		getResource: ({ key }) => ({ resource: key.value === volume.id ? volume : state.resource }),
		updateResource: ({ run, regions }) => {
			if (run !== undefined) environment.run = run;
			if (regions !== undefined) service.value.regions = regions.targets;
			return {};
		},
	});
	return fixture;
}

const updates = (fixture: ReturnType<typeof attachFixture>) => fixture.api.requests(ResourceService, "updateResource");

test("attaching a volume in another region moves the service to one replica there, then saves the volume", async () => {
	const fixture = await renderSettings(attachFixture(), "compute");
	await page.getByRole("button", { name: "Attach a volume", exact: true }).click();
	await page
		.getByRole("form", { name: "Attach a volume" })
		.getByRole("button", { name: "Volume", exact: true })
		.click();
	await page.getByRole("option", { name: /pgdata/ }).click();
	await field("Folder").fill("/var/lib/postgresql");
	await field("Runs as user").fill("999");
	await page.getByRole("button", { name: "Attach volume", exact: true }).click();
	expect(updates(fixture)).toHaveLength(0);
	await page.getByRole("button", { name: "Move and attach", exact: true }).click();
	await expect.poll(() => updates(fixture)).toHaveLength(2);
	expect(updates(fixture)[0]?.regions?.targets).toMatchObject({
		[VOLUME_REGION]: { enabled: true, minReplicas: 1, maxReplicas: 1, cpu: "100m" },
	});
	expect(updates(fixture)[1]).toMatchObject({
		runRevision: 3n,
		run: {
			env: { LOG_LEVEL: "info" },
			volume: { volumeId: "res-vol", path: "/var/lib/postgresql", user: 999n },
		},
	});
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
