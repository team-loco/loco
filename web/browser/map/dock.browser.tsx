import { create } from "@bufbuild/protobuf";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { PlacementStatus } from "@gen/loco/deployment/v1/deployment_pb";
import {
	AttachedVolumeSchema,
	ResourceSchema,
	ResourceService,
	ResourceType,
	VolumeStateSchema,
} from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { asReader, box, mapApi, openMap, service } from "./map-fixture";

const HOUR = 3_600_000;

function volume(name: string, region = "us-ca-1", deletedInHours?: number) {
	const made = create(ResourceSchema, {
		id: `res-${name}`,
		workspaceId: "wks-1",
		slug: name,
		name,
		type: ResourceType.VOLUME,
		environments: [{ environmentId: "env-1", spec: { spec: { case: "volume", value: { region, sizeGib: 10 } } } }],
	});
	if (deletedInHours !== undefined)
		made.environments[0]!.volume = create(VolumeStateSchema, {
			deleteAfter: timestampFromDate(new Date(Date.now() + deletedInHours * HOUR)),
		});
	return made;
}

function mounting(slug: string, mounted: string, regions = ["us-ca-1"]) {
	const made = service(slug, regions);
	made.environments[0]!.attachedVolume = create(AttachedVolumeSchema, {
		volumeId: `res-${mounted}`,
		volumeName: mounted,
	});
	return made;
}

const api = (resources: ReturnType<typeof service>[]) =>
	mapApi("PUBLIC_URL", resources).on(ResourceService, {
		updateResource: () => ({}),
		restoreVolume: () => ({}),
	});

const shelf = () => page.getByRole("group", { name: "Not attached" });
const move = (name: string) => page.getByRole("button", { name: `Move volume ${name}` });
const boxNamed = (name: string) => document.querySelector(`[data-box="res-${name}"]`);

test("an attached volume is docked under its service, and a spare one waits on the shelf", async () => {
	await openMap(api([mounting("web", "pgdata"), service("api", ["us-ca-1"]), volume("pgdata"), volume("scratch")]));
	await expect.element(move("pgdata")).toBeVisible();
	await expect.element(shelf().getByRole("button", { name: "Move volume scratch" })).toBeVisible();
	await expect.element(shelf().getByText("pgdata")).not.toBeInTheDocument();
	expect(boxNamed("pgdata")).toBeNull();
});

test("attaching a spare volume asks for the folder and sends nothing before it is confirmed", async () => {
	const fake = api([service("web", ["us-ca-1"]), service("far", ["eu-de-1"]), volume("scratch")]);
	await openMap(fake);
	await move("scratch").click();
	await expect.element(page.getByText("Other region")).toBeVisible();
	await page.getByRole("button", { name: "Attach to web" }).click();
	const dialog = page.getByRole("alertdialog");
	await expect.element(dialog.getByRole("button", { name: "Attach volume" })).toBeDisabled();
	await dialog.getByRole("textbox", { name: "Folder" }).fill("/data");
	expect(fake.requests(ResourceService, "updateResource")).toHaveLength(0);
	await dialog.getByRole("button", { name: "Attach volume" }).click();
	await expect.element(dialog).not.toBeInTheDocument();
	const [sent] = fake.requests(ResourceService, "updateResource");
	expect(sent).toMatchObject({ resourceId: "res-web", run: { volume: { volumeId: "res-scratch", path: "/data" } } });
});

test("dragging a docked volume to the shelf detaches it once confirmed, and Escape drops a held one", async () => {
	const fake = api([mounting("web", "pgdata"), volume("pgdata"), volume("scratch")]);
	await openMap(fake);
	await move("pgdata").click();
	await expect.element(page.getByText("Docked here")).toBeVisible();
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByText("Docked here")).not.toBeInTheDocument();

	await userEvent.dragAndDrop(move("pgdata"), shelf());
	const dialog = page.getByRole("alertdialog", { name: "Detach pgdata from web?" });
	await expect.element(dialog).toBeVisible();
	expect(fake.requests(ResourceService, "updateResource")).toHaveLength(0);
	await dialog.getByRole("button", { name: "Detach volume" }).click();
	await expect.element(dialog).not.toBeInTheDocument();
	const [sent] = fake.requests(ResourceService, "updateResource");
	expect(sent?.resourceId).toBe("res-web");
	expect(sent?.run?.volume).toBeUndefined();
});

test("someone who can't write can't pick a volume up or restore one", async () => {
	await openMap(asReader(api([mounting("web", "pgdata"), volume("pgdata"), volume("old", "us-ca-1", 5)])));
	await expect.element(page.getByRole("link", { name: "Volume pgdata" })).toBeVisible();
	await expect.element(move("pgdata")).not.toBeInTheDocument();
	await expect.element(shelf().getByRole("button", { name: "Restore" })).toBeDisabled();
});

test("a deleted volume on the shelf says the time left and restores", async () => {
	const fake = api([service("web", ["us-ca-1"]), volume("old", "us-ca-1", 5)]);
	await openMap(fake);
	await expect.element(shelf().getByText("5 hours left to restore")).toBeVisible();
	await expect.element(move("old")).not.toBeInTheDocument();
	await shelf().getByRole("button", { name: "Restore" }).click();
	await expect.poll(() => fake.requests(ResourceService, "restoreVolume")).toHaveLength(1);
});

test("a service whose replica stopped for a redeploy says its volume holds the data", async () => {
	const web = mounting("web", "pgdata");
	web.environmentStatuses = create(ResourceSchema, {
		environmentStatuses: [
			{
				environmentId: "env-1",
				regions: [
					{
						region: "us-ca-1",
						placementStatus: PlacementStatus.DEPLOYING,
						readyReplicas: 0,
						desiredReplicas: 1,
						lastGoodDeploymentId: "dep-1",
					},
				],
			},
		],
	}).environmentStatuses;
	await openMap(api([web, volume("pgdata")]));
	await expect.poll(() => document.body.textContent).toContain("web has stopped. The volume is holding the data.");
	await expect.element(box("web")).toBeVisible();
});
