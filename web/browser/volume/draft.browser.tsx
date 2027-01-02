import { Code, ConnectError } from "@connectrpc/connect";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { ResourceService, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { draft, EAST, REGION, regionInventory, renderService, serviceFixture } from "../scaling/service-fixture";

const field = (name: string) => page.getByRole("textbox", { name, exact: true });
const button = (name: string) => page.getByRole("button", { name, exact: true });
const section = (name: string) => page.getByRole("button", { name: new RegExp(`^${name}`) });

function volumeFixture() {
	const fixture = serviceFixture();
	fixture.api.on(ResourceService, {
		listRegions: () => ({ regions: regionInventory.map((region) => ({ ...region, volumes: true })) }),
		createResource: (request) => {
			return { resourceId: request.type === ResourceType.VOLUME ? "res-vol" : "res-1" };
		},
	});
	return fixture;
}

async function fillVolume() {
	await section("Volume").click();
	await button("Add volume").click();
	await field("Size").fill("5");
	await field("Folder").fill("/data");
}

test("a service draft with a volume creates the volume and deploys one replica in one region with it", async () => {
	const fixture = volumeFixture();
	await renderService(fixture, draft({ regions: [REGION, EAST], replicas: 3, maxReplicas: 3, port: "8080" }));
	await fillVolume();
	await expect.element(field("Name").nth(1)).toHaveValue("shop-volume");
	await expect
		.element(page.getByRole("button", { name: new RegExp(`^${EAST}`) }))
		.toHaveAttribute("aria-pressed", "false");
	await button("Deploy shop").click();
	await expect.poll(() => fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(1);
	expect(fixture.api.requests(ResourceService, "createResource")).toMatchObject([
		{ name: "shop-volume", spec: { spec: { case: "volume", value: { region: REGION, sizeGib: 5 } } } },
		{ name: "shop", spec: { spec: { case: "service", value: { regions: { [REGION]: { maxReplicas: 1 } } } } } },
	]);
	expect(fixture.api.requests(DeploymentService, "createDeployment")[0]).toMatchObject({
		regions: [REGION],
		spec: { spec: { value: { volume: { volumeId: "res-vol", path: "/data" } } } },
	});
});

test("a volume that can't be created stops the deploy before the service exists", async () => {
	const fixture = volumeFixture();
	fixture.api.on(ResourceService, {
		createResource: () => {
			throw new ConnectError("the region has no room", Code.ResourceExhausted);
		},
	});
	await renderService(fixture, draft({ port: "8080" }));
	await fillVolume();
	await button("Deploy shop").click();
	await expect
		.element(page.getByText("Couldn't create the volume shop-volume: the region has no room", { exact: false }))
		.toBeVisible();
	expect(fixture.api.requests(ResourceService, "createResource")).toHaveLength(1);
	expect(fixture.api.requests(DeploymentService, "createDeployment")).toHaveLength(0);
});

test("a failed deploy names the volume it left, which holds the draft to its region", async () => {
	const fixture = volumeFixture();
	fixture.api.on(DeploymentService, {
		createDeployment: () => {
			throw new ConnectError("no capacity", Code.ResourceExhausted);
		},
	});
	await renderService(fixture, draft({ port: "8080" }));
	await fillVolume();
	await button("Deploy shop").click();
	await expect.element(page.getByText("The volume shop-volume was created and stays.", { exact: false })).toBeVisible();
	await page.getByRole("button", { name: new RegExp(`^${EAST}`) }).click();
	await expect.element(page.getByText(`shop-volume is in ${REGION}. Deploy there to use it.`)).toBeVisible();
	const created = fixture.api.requests(ResourceService, "createResource").length;
	await button("Deploy shop").click();
	expect(fixture.api.requests(ResourceService, "createResource")).toHaveLength(created);
});

test("a volume can't take the service's name", async () => {
	const fixture = volumeFixture();
	await renderService(fixture, draft({ port: "8080" }));
	await fillVolume();
	await field("Name").nth(1).fill("Shop");
	await expect.element(page.getByText("The service takes this name. Pick another.")).toBeVisible();
	await button("Deploy shop").click();
	expect(fixture.api.requests(ResourceService, "createResource")).toHaveLength(0);
});

test("renaming a draft after a failed deploy keeps the name of the volume it created", async () => {
	const fixture = volumeFixture();
	fixture.api.on(ResourceService, {
		createResource: (request) => {
			if (request.type === ResourceType.VOLUME) return { resourceId: "res-vol" };
			throw new ConnectError("that name is taken", Code.AlreadyExists);
		},
	});
	await renderService(fixture, draft({ port: "8080" }));
	await fillVolume();
	await button("Deploy shop").click();
	await expect.element(page.getByText("The volume shop-volume was created and stays.", { exact: false })).toBeVisible();
	await field("Name").first().fill("store");
	await field("Name").first().click();
	await userEvent.tab();
	await expect.element(button("Deploy store")).toBeVisible();
	await expect.element(field("Name").nth(1)).toHaveValue("shop-volume");
	await page.getByRole("button", { name: new RegExp(`^${EAST}`) }).click();
	await expect.element(page.getByText(`shop-volume is in ${REGION}. Deploy there to use it.`)).toBeVisible();
});
