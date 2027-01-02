import { clone, create } from "@bufbuild/protobuf";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { PlacementStatus } from "@gen/loco/deployment/v1/deployment_pb";
import {
	AttachedVolumeSchema,
	ResourceSchema,
	ResourceService,
	ResourceType,
	RunSettingsSchema,
	VolumeStateSchema,
} from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { asReader, box, mapApi, middleOf, openMap, service } from "./map-fixture";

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

/** What a list leaves out, and a save has to send back. */
const RUN = { env: { LOG_LEVEL: "info" }, command: ["serve"], args: ["--port", "8080"] };

/** The resource as it is read on its own, with its run settings. */
function whole(made: ReturnType<typeof service>) {
	const read = clone(ResourceSchema, made);
	read.environments[0]!.run = create(RunSettingsSchema, {
		...RUN,
		...(read.environments[0]!.attachedVolume && {
			volume: { volumeId: read.environments[0]!.attachedVolume.volumeId, path: "/data" },
		}),
	});
	return read;
}

const api = (resources: ReturnType<typeof service>[]) =>
	mapApi("PUBLIC_URL", resources).on(ResourceService, {
		getResource: (request) => {
			const found = resources.find(({ id }) => id === request.key.value);
			return { resource: found && whole(found) };
		},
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

const updates = (fake: ReturnType<typeof api>) => fake.requests(ResourceService, "updateResource");

/** Picks the spare volume up, drops it on web and fills in the folder. */
async function attachScratch() {
	await move("scratch").click();
	await page.getByRole("button", { name: "Attach to web" }).click();
	const dialog = page.getByRole("dialog", { name: "Attach scratch to web?" });
	await dialog.getByRole("textbox", { name: "Folder" }).fill("/data");
	return dialog;
}

test("attaching a spare volume sends nothing before it is confirmed, then the run settings with it", async () => {
	const fake = api([service("web", ["us-ca-1"]), service("far", ["eu-de-1"]), volume("scratch")]);
	await openMap(fake);
	await move("scratch").click();
	await expect.element(page.getByText("Other region")).toBeVisible();
	await page.getByRole("button", { name: "Attach to web" }).click();
	const dialog = page.getByRole("dialog", { name: "Attach scratch to web?" });
	await dialog.getByRole("textbox", { name: "Folder" }).fill("/data");
	await dialog.getByRole("textbox", { name: "Runs as user" }).fill("999");
	expect(updates(fake)).toHaveLength(0);
	await dialog.getByRole("button", { name: "Attach", exact: true }).click();
	await expect.element(dialog).not.toBeInTheDocument();
	expect(updates(fake)).toMatchObject([
		{ resourceId: "res-web", run: { ...RUN, volume: { volumeId: "res-scratch", path: "/data", user: 999n } } },
	]);
});

test("a refused attach says why and stays open", async () => {
	const fake = api([service("web", ["us-ca-1"]), volume("scratch")]).on(ResourceService, {
		updateResource: () => {
			throw new ConnectError("the volume is in use", Code.FailedPrecondition);
		},
	});
	await openMap(fake);
	const dialog = await attachScratch();
	await dialog.getByRole("button", { name: "Attach", exact: true }).click();
	await expect.element(dialog.getByText(/volume is in use/i)).toBeVisible();
});

test("a failed read of the service offers a retry and no attach", async () => {
	const fake = api([service("web", ["us-ca-1"]), volume("scratch")]).on(ResourceService, {
		getResource: () => {
			throw new ConnectError("no", Code.Internal);
		},
	});
	await openMap(fake);
	await move("scratch").click();
	await page.getByRole("button", { name: "Attach to web" }).click();
	const dialog = page.getByRole("dialog");
	await expect.element(dialog.getByRole("button", { name: "Retry" })).toBeVisible();
	await expect.element(dialog.getByRole("button", { name: "Attach", exact: true })).not.toBeInTheDocument();
});

test("dragging a volume onto a box asks for its folder", async () => {
	await openMap(api([service("web", ["us-ca-1"]), volume("scratch")]));
	await userEvent.dragAndDrop(move("scratch"), box("web"));
	await expect.element(page.getByRole("dialog", { name: "Attach scratch to web?" })).toBeVisible();
});

test("dragging a docked volume to the shelf detaches it once confirmed, keeping the run settings", async () => {
	const fake = api([mounting("web", "pgdata"), volume("pgdata"), volume("scratch")]);
	await openMap(fake);
	await move("pgdata").click();
	await expect.element(page.getByText("Docked here")).toBeVisible();
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByText("Docked here")).not.toBeInTheDocument();

	await userEvent.dragAndDrop(move("pgdata"), shelf());
	const dialog = page.getByRole("alertdialog", { name: "Detach pgdata from web?" });
	await expect.element(dialog).toBeVisible();
	expect(updates(fake)).toHaveLength(0);
	await dialog.getByRole("button", { name: "Detach volume" }).click();
	await expect.element(dialog).not.toBeInTheDocument();
	const [sent] = updates(fake);
	expect(sent).toMatchObject({ resourceId: "res-web", run: RUN });
	expect(sent?.run?.volume).toBeUndefined();
});

test("Escape during a drag takes the volume back", async () => {
	await openMap(api([service("web", ["us-ca-1"]), volume("scratch")]));
	await expect.element(move("scratch")).toBeVisible();
	await expect.element(box("web")).toBeVisible();
	const from = middleOf(move("scratch").element());
	const at = (element: Element) => {
		const { x, y } = middleOf(element);
		return { clientX: x, clientY: y, buttons: 1, bubbles: true };
	};
	const press = { button: 0, pointerType: "mouse", bubbles: true, clientX: from.x, clientY: from.y };
	move("scratch").element().dispatchEvent(new PointerEvent("pointerdown", press));
	window.dispatchEvent(new PointerEvent("pointermove", at(box("web").element())));
	await expect.element(page.getByRole("button", { name: "Attach to web" })).toBeVisible();
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByRole("button", { name: "Attach to web" })).not.toBeInTheDocument();
	window.dispatchEvent(new PointerEvent("pointerup", { bubbles: true }));
	await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
});

test("a volume of a service set by loco.yaml can't be dropped off it", async () => {
	const web = mounting("web", "pgdata");
	web.partial = "web";
	await openMap(api([web, volume("pgdata"), volume("scratch")]));
	await userEvent.dragAndDrop(move("pgdata"), shelf());
	await expect.element(shelf().getByText("Set in loco.yaml")).toBeVisible();
	await expect.element(page.getByRole("alertdialog")).not.toBeInTheDocument();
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
