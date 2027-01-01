import { Code, ConnectError } from "@connectrpc/connect";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { DatabaseEngine, DatabaseService } from "@gen/loco/database/v1/database_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import {
	base,
	config,
	REGION,
	regionInventory,
	renderService,
	serviceFixture,
	WORKSPACE,
} from "../scaling/service-fixture";

const databases = [
	{ engine: DatabaseEngine.POSTGRESQL, version: "18", cpu: "500m", memory: "1Gi", defaultDiskGib: 10 },
	{ engine: DatabaseEngine.REDIS, version: "8", cpu: "100m", memory: "256Mi", defaultDiskGib: 1 },
	{ engine: DatabaseEngine.MONGODB, version: "8", cpu: "500m", memory: "1Gi", defaultDiskGib: 10 },
];

const field = (name: string) => page.getByRole("textbox", { name, exact: true });
const drawer = () => page.getByRole("dialog", { name: "orders", exact: true });
const submit = () => page.getByRole("button", { name: "Create orders", exact: true });
const engine = (name: string) => drawer().getByRole("button", { name, exact: true });

function databaseFixture() {
	const fixture = serviceFixture();
	fixture.api
		.on(ConfigService, {
			getConfig: () => ({
				...config,
				databases,
			}),
		})
		.on(DatabaseService, { createDatabase: () => ({ serviceId: "res-1", volumeId: "res-2" }) })
		.on(ResourceService, {
			listRegions: () => ({ regions: regionInventory.map((region) => ({ ...region, volumes: true })) }),
		});
	return fixture;
}

async function openDraft(entry = "New database", fixture = databaseFixture()) {
	const result = await renderService(fixture, undefined, `${base}/resources?env=production`);
	await page.getByRole("button", { name: "New resource", exact: true }).click();
	await page.getByRole("menuitem", { name: entry, exact: true }).click();
	await field("Name").fill("orders");
	await page.getByRole("dialog", { name: entry }).getByRole("button", { name: "Continue" }).click();
	await expect.element(drawer()).toBeVisible();
	return { ...result, ...fixture };
}

test("a database draft shows the engine's version and size from the API", async () => {
	await openDraft();
	await expect.element(engine("PostgreSQL")).toHaveAttribute("aria-pressed", "true");
	await expect.element(drawer()).toMatchTextContent(/Version\s*18\s*CPU\s*0\.5 vCPU\s*Memory\s*1 Gi/);
	await expect.element(drawer().getByText("It has one replica and no public address.", { exact: false })).toBeVisible();
	await expect.element(field("Size")).toHaveValue("10");
	await engine("Redis").click();
	await expect.element(drawer()).toMatchTextContent(/Version\s*8\s*CPU\s*0\.1 vCPU\s*Memory\s*256 Mi/);
	await expect.element(field("Size")).toHaveValue("1");
});

test("creating sends the engine, region and size, and opens the service", async () => {
	const { api, router } = await openDraft();
	await field("Size").fill("20");
	await submit().click();
	await expect.poll(() => api.requests(DatabaseService, "createDatabase")).toHaveLength(1);
	expect(api.requests(DatabaseService, "createDatabase")[0]).toMatchObject({
		environmentId: "env-1",
		name: "orders",
		engine: DatabaseEngine.POSTGRESQL,
		region: REGION,
		diskGib: 20,
	});
	await expect.poll(() => router.state.location.pathname).toBe(`${base}/resource/res-1`);
});

test("New cache starts with Redis", async () => {
	const { api } = await openDraft("New cache");
	await expect.element(engine("Redis")).toHaveAttribute("aria-pressed", "true");
	await submit().click();
	await expect.poll(() => api.requests(DatabaseService, "createDatabase")).toHaveLength(1);
	expect(api.requests(DatabaseService, "createDatabase")[0]).toMatchObject({
		engine: DatabaseEngine.REDIS,
		diskGib: 1,
	});
});

test.each([
	[
		Code.AlreadyExists,
		"The workspace already has a resource with this name, and its environments share their names; choose another name for the database: orders is a service.",
	],
	[
		Code.InvalidArgument,
		"A database's name must start with a letter from a to z and have at most 58 characters, because other services connect to it by that name.",
	],
	[Code.Unavailable, "Could not read the database's image from its registry; try again in a few minutes."],
	[Code.FailedPrecondition, "The region has no room for the volume."],
	[Code.ResourceExhausted, "The workspace is at its volume storage limit."],
	[Code.PermissionDenied, "You cannot create resources in this workspace."],
])("a refusal with code %s shows the API's words and keeps the draft", async (code, message) => {
	const fixture = databaseFixture();
	fixture.api.on(DatabaseService, {
		createDatabase: () => {
			throw new ConnectError(message, code);
		},
	});
	await openDraft("New database", fixture);
	await submit().click();
	await expect.element(drawer().getByRole("alert")).toMatchTextContent(message);
	await expect.element(submit()).toBeEnabled();
});

test("the draft is listed with the services", async () => {
	await openDraft();
	await page.getByRole("button", { name: "Close", exact: true }).click();
	const services = page.getByRole("table", { name: "Services" });
	await expect.element(services.getByText("orders", { exact: true })).toBeVisible();
});

test("while the engines load, the draft says it is loading", async () => {
	const fixture = databaseFixture();
	const pending = fixture.api.hold<never>();
	fixture.api.on(ConfigService, { getConfig: async () => await pending.response });
	await openDraft("New database", fixture);
	await expect.element(page.getByRole("status", { name: "Loading draft" })).toBeVisible();
	await expect.element(submit()).not.toBeInTheDocument();
});

test("a failed read of the engines says so and offers no Create", async () => {
	const fixture = databaseFixture();
	fixture.api.on(ConfigService, {
		getConfig: () => {
			throw new ConnectError("unavailable", Code.Unavailable);
		},
	});
	await openDraft("New database", fixture);
	await expect.element(drawer().getByRole("alert")).toMatchTextContent("Couldn’t load the service defaults");
	await expect.element(submit()).not.toBeInTheDocument();
});

test("someone without write access is told why no database can be made", async () => {
	const fixture = databaseFixture();
	fixture.api.on(TokenService, {
		getScopes: () => ({ scopes: [{ entityType: EntityType.WORKSPACE, entityId: WORKSPACE, scope: Scope.READ }] }),
	});
	await renderService(fixture, undefined, `${base}/resources?env=production&new=database`);
	const dialog = page.getByRole("dialog", { name: "New database" });
	const reason = "Creating a resource needs write access to this workspace.";
	await expect.element(dialog.getByText(reason, { exact: true })).toBeVisible();
	await expect.element(field("Name")).not.toBeInTheDocument();
});

function offering(offered: typeof databases) {
	const fixture = databaseFixture();
	fixture.api.on(ConfigService, { getConfig: () => ({ ...config, databases: offered }) });
	return fixture;
}

test("a draft whose engine isn't offered asks for one and creates nothing", async () => {
	const { api } = await openDraft("New cache", offering(databases.filter((d) => d.engine !== DatabaseEngine.REDIS)));
	await expect.element(drawer().getByText("Pick an engine.", { exact: true })).toBeVisible();
	await expect.element(engine("PostgreSQL")).toHaveAttribute("aria-pressed", "false");
	await submit().click();
	await expect.element(drawer().getByRole("alert")).toMatchTextContent("Pick an engine.");
	expect(api.requests(DatabaseService, "createDatabase")).toHaveLength(0);
});

test("a server that offers no databases says so and keeps Discard", async () => {
	await openDraft("New database", offering([]));
	const none = "This Loco server offers no databases.";
	await expect.element(drawer().getByText(none, { exact: true })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Discard draft" })).toBeVisible();
});
