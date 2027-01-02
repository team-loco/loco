import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import {
	ResourceSchema,
	ResourceService,
	ResourceType,
	RunSettingsSchema,
	type Resource,
} from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope } from "@gen/loco/token/v1/token_pb";

import { renderResource, settingsFixture } from "../settings/settings-fixture";

const ROUTE = "/org/org-1/wks/ws-1/resource/res-1?env=production";
const REGION = "us-va-1";

interface Options {
	id: string;
	name: string;
	regions?: string[];
	replicas?: number;
	/** The volume its stored run settings mount. */
	volumeId?: string;
	partial?: string;
	warnings?: string[];
}

function service({ id, name, regions = [REGION], replicas = 1, volumeId, partial, warnings = [] }: Options): Resource {
	const targets = Object.fromEntries(
		regions.map((region) => [region, { enabled: true, minReplicas: replicas, maxReplicas: replicas }]),
	);
	return create(ResourceSchema, {
		id,
		workspaceId: "ws-1",
		slug: name,
		name,
		type: ResourceType.SERVICE,
		...(partial === undefined ? {} : { partial }),
		environments: [
			{
				environmentId: "env-1",
				runRevision: 2n,
				spec: { spec: { case: "service", value: { regions: targets } } },
				run: create(RunSettingsSchema, {
					env: { LOG_LEVEL: "info" },
					...(volumeId === undefined ? {} : { volume: { volumeId, path: "/data" } }),
				}),
				volumeWarnings: warnings,
			},
		],
	});
}

function attachFixture(services: Resource[]) {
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
				spec: { spec: { case: "volume", value: { region: REGION, sizeGib: 10 } } },
				volume: { minSizeGib: 10 },
			},
		],
	});
	fixture.state.resource = volume;
	fixture.api.on(ResourceService, {
		getResource: ({ key }) => ({ resource: services.find((other) => other.id === key.value) ?? volume }),
		listWorkspaceResources: () => ({ resources: [volume, ...services] }),
		listVolumeUsage: () => ({ volumes: [] }),
		listVolumeBackups: () => ({ enabled: true, backups: {} }),
		listRegions: () => ({ regions: [{ region: REGION, volumes: true }] }),
		updateResource: () => ({}),
	});
	return fixture;
}

const dialog = () => page.getByRole("dialog", { name: "Attach to a resource" });
const attach = () => dialog().getByRole("button", { name: "Attach", exact: true });
const option = (name: string) => page.getByRole("option", { name, exact: true });

async function open(fixture: ReturnType<typeof attachFixture>, options: { scope?: Scope } = {}) {
	await renderResource(fixture, { route: ROUTE, ...options });
	await page.getByRole("button", { name: "Attach to a resource", exact: true }).click();
	await expect.element(dialog()).toBeVisible();
}

async function pick(name: string) {
	await dialog().getByRole("button", { name: "Resource" }).click();
	await option(name).click();
}

const updates = (fixture: ReturnType<typeof attachFixture>) => fixture.api.requests(ResourceService, "updateResource");

test("only services in the volume's region without a volume are offered", async () => {
	const holder = service({ id: "res-4", name: "holder" });
	const fixture = attachFixture([
		service({ id: "res-2", name: "api" }),
		service({ id: "res-3", name: "abroad", regions: ["eu-west-1"] }),
		holder,
	]);
	fixture.api.on(ResourceService, {
		listWorkspaceResources: () => ({
			resources: [
				service({ id: "res-2", name: "api" }),
				service({ id: "res-3", name: "abroad", regions: ["eu-west-1"] }),
				holder,
				create(ResourceSchema, {
					id: "vol-2",
					type: ResourceType.VOLUME,
					environments: [{ environmentId: "env-1", volume: { usedBy: { resourceId: "res-4" } } }],
				}),
			],
		}),
	});
	await open(fixture);
	await dialog().getByRole("button", { name: "Resource" }).click();
	await expect.element(option("api")).toBeVisible();
	await expect.element(page.getByRole("option")).toHaveLength(1);
});

test("attaching sends the mount with the run settings the service has", async () => {
	const fixture = attachFixture([service({ id: "res-2", name: "api" })]);
	await open(fixture);
	await pick("api");
	await dialog().getByRole("textbox", { name: "Folder" }).fill("/var/lib/data");
	await expect.element(dialog().getByText("/var/lib/postgresql/data", { exact: true })).toBeVisible();
	await attach().click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(updates(fixture)[0]).toMatchObject({
		resourceId: "res-2",
		runRevision: 2n,
		run: { env: { LOG_LEVEL: "info" }, volume: { volumeId: "res-1", path: "/var/lib/data" } },
	});
	expect(updates(fixture)[0]?.regions).toBeUndefined();
	await expect.element(dialog()).not.toBeInTheDocument();
});

test("a service with more replicas and regions is moved to one replica in the volume's region", async () => {
	const fixture = attachFixture([service({ id: "res-2", name: "api", regions: [REGION, "eu-west-1"], replicas: 3 })]);
	await open(fixture);
	await pick("api");
	await expect.element(dialog().getByText(/It stops running in eu-west-1\./)).toBeVisible();
	await dialog().getByRole("textbox", { name: "Folder" }).fill("/data");
	await attach().click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	expect(Object.keys(updates(fixture)[0]?.regions?.targets ?? {})).toEqual([REGION]);
	expect(updates(fixture)[0]?.regions?.targets[REGION]).toMatchObject({ minReplicas: 1, maxReplicas: 1 });
});

for (const [title, other, scope, reason] of [
	["loco.yaml manages", service({ id: "res-2", name: "api", partial: "shop" }), undefined, /^loco\.yaml manages api/],
	["the caller can't write", service({ id: "res-2", name: "api" }), Scope.READ, /^You need Write on api/],
	[
		"already mounts a volume",
		service({ id: "res-2", name: "api", volumeId: "vol-9" }),
		undefined,
		/already has a volume/,
	],
] as const) {
	test(`a service that ${title} can't be attached`, async () => {
		await open(attachFixture([other]), scope === undefined ? {} : { scope });
		await pick("api");
		await expect.element(dialog().getByText(reason)).toBeVisible();
		await expect.element(attach()).not.toBeInTheDocument();
	});
}

test("the dialog stays open while attaching and keeps a refusal", async () => {
	const fixture = attachFixture([service({ id: "res-2", name: "api" })]);
	let refuse = () => {};
	fixture.api.on(ResourceService, {
		updateResource: async () =>
			await new Promise<never>((_, reject) => {
				refuse = () => {
					reject(new ConnectError("the volume is being deleted", Code.FailedPrecondition));
				};
			}),
	});
	await open(fixture);
	await pick("api");
	await dialog().getByRole("textbox", { name: "Folder" }).fill("/data");
	await attach().click();
	await expect.poll(() => updates(fixture)).toHaveLength(1);
	await expect.element(dialog().getByRole("button", { name: "Resource" })).toBeDisabled();
	await userEvent.keyboard("{Escape}");
	refuse();
	await expect.element(dialog().getByRole("alert")).toMatchTextContent("The volume is being deleted");
});

test("the page shows what the API warns about a mounted volume", async () => {
	const warning = "Files in /var/cache are deleted with the replica.";
	const fixture = attachFixture([service({ id: "res-2", name: "api", volumeId: "res-1", warnings: [warning] })]);
	const volume = fixture.state.resource;
	volume.environments[0]!.volume!.usedBy = create(ResourceSchema, {
		environments: [{ environmentId: "env-1", volume: { usedBy: { resourceId: "res-2", resourceName: "api" } } }],
	}).environments[0]!.volume!.usedBy!;
	await renderResource(fixture, { route: ROUTE });
	await expect.element(page.getByText(warning)).toBeVisible();
});

test("a caller who can't read the service is told why it can't be detached", async () => {
	const fixture = attachFixture([]);
	fixture.state.resource.environments[0]!.volume!.usedBy = create(ResourceSchema, {
		environments: [{ environmentId: "env-1", volume: { usedBy: { resourceId: "res-2", resourceName: "api" } } }],
	}).environments[0]!.volume!.usedBy!;
	const scopes = [{ entityType: EntityType.RESOURCE, entityId: "res-1", scope: Scope.READ }];
	await renderResource(fixture, { route: ROUTE, scopes });
	await expect.element(page.getByRole("button", { name: "Detach from api" })).toBeDisabled();
	expect(fixture.api.requests(ResourceService, "getResource").map((sent) => sent.key.value)).not.toContain("res-2");
});
