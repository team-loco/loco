import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { ResourceSchema, ResourceService, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import type { BucketDraft } from "@/lib/drafts";
import {
	EAST,
	OFFLINE,
	REGION,
	WORKSPACE,
	base,
	config,
	key,
	renderService,
	serviceFixture,
} from "../scaling/service-fixture";

const field = (name: string) => page.getByRole("textbox", { name, exact: true });
const dialog = () => page.getByRole("dialog", { name: "New bucket", exact: true });
const drawer = () => page.getByRole("dialog", { name: "uploads", exact: true });
const submit = () => page.getByRole("button", { name: "Create uploads", exact: true });
const saved = () => JSON.parse(localStorage.getItem(key) ?? "[]") as BucketDraft[];
const search = (router: { state: { location: { search: string } } }, param: string) =>
	new URLSearchParams(router.state.location.search).get(param);

const existing = create(ResourceSchema, {
	id: "res-photos",
	workspaceId: WORKSPACE,
	name: "photos",
	slug: "photos",
	type: ResourceType.BUCKET,
});

function bucketFixture() {
	const fixture = serviceFixture();
	fixture.api.on(ResourceService, {
		listWorkspaceResources: () => ({ resources: [existing], totalCount: 1 }),
		createResource: () => ({ resourceId: "res-1" }),
		getResource: (request) => {
			if (request.key.case !== "slugKey") return { resource: fixture.state.resources[0] };
			if (request.key.value.slug === existing.slug) return { resource: existing };
			throw new ConnectError("resource not found", Code.NotFound);
		},
	});
	return fixture;
}

async function openDraft(fixture = bucketFixture()) {
	const result = await renderService(fixture, undefined, `${base}/resources?env=production`);
	await page.getByRole("button", { name: "New resource", exact: true }).click();
	await page.getByRole("menuitem", { name: "New bucket", exact: true }).click();
	await field("Name").fill("uploads");
	await dialog().getByRole("button", { name: "Continue", exact: true }).click();
	await expect.element(drawer()).toBeVisible();
	return { ...result, ...fixture };
}

test("the menu offers a bucket and the dialog asks only for a name that is free", async () => {
	await renderService(bucketFixture(), undefined, `${base}/resources?env=production`);
	await page.getByRole("button", { name: "New resource", exact: true }).click();
	const items = page.getByRole("menu", { name: "Resource types", exact: true }).getByRole("menuitem");
	const labels = [
		"New service",
		"New job",
		"New bucket",
		"New volume",
		/Database\s*Soon/,
		/Cache\s*Soon/,
		/Queue\s*Soon/,
	];
	await expect.element(items).toHaveLength(labels.length);
	for (const [index, label] of labels.entries()) await expect.element(items.nth(index)).toMatchTextContent(label);
	await page.getByRole("menuitem", { name: "New bucket", exact: true }).click();
	const ask = dialog();
	const next = ask.getByRole("button", { name: "Continue", exact: true });
	await expect.element(field("Name")).toHaveValue("");
	await expect.element(next).toBeDisabled();
	await field("Name").fill("Photos");
	await expect.element(ask.getByText("photos already exists in this workspace", { exact: false })).toBeVisible();
	await expect.element(next).toBeDisabled();
	await field("Name").fill("9lives");
	await expect.element(ask.getByText("Start the name with a letter", { exact: true })).toBeVisible();
	await field("Name").fill("uploads");
	await expect.element(next).toBeEnabled();
});

test("the draft shows a region and expiry rules", async () => {
	await openDraft();
	await expect.element(page.getByRole("heading", { name: "Region", exact: true })).toBeVisible();
	await expect.element(page.getByRole("heading", { name: "Expire objects", exact: true })).toBeVisible();
	const home = page.getByRole("button", { name: `Store in ${REGION}`, exact: true });
	const east = page.getByRole("button", { name: `Store in ${EAST}`, exact: true });
	await expect.element(home).toHaveAttribute("aria-pressed", "true");
	await east.click();
	await expect.element(east).toHaveAttribute("aria-pressed", "true");
	await expect.element(home).toHaveAttribute("aria-pressed", "false");
	await east.click();
	await expect.element(east).toHaveAttribute("aria-pressed", "true");
	await page.getByRole("button", { name: "Add rule", exact: true }).click();
	await expect
		.element(page.getByText("No folder set. Deletes every object in the bucket 30 days after it was written."))
		.toBeVisible();
	await field("Folder").fill("tmp");
	await expect.element(page.getByText("Deletes objects under tmp/ 30 days after they were written.")).toBeVisible();
});

test("an invalid rule blocks Create, and a valid draft creates the bucket and opens its page", async () => {
	const { api, router } = await openDraft();
	await page.getByRole("button", { name: "Store in us-va-1", exact: true }).click();
	await page.getByRole("button", { name: "Add rule", exact: true }).click();
	await field("Days").fill("");
	await submit().click();
	await expect.element(drawer().getByRole("alert")).toHaveTextContent("Enter a number of days for each rule.");
	expect(api.requests(ResourceService, "createResource")).toHaveLength(0);
	await field("Days").fill("7");
	await field("Folder").fill("/tmp");
	await page.getByRole("button", { name: "Add rule", exact: true }).click();
	await page.getByRole("textbox", { name: "Folder", exact: true }).nth(1).fill("tmp");
	await submit().click();
	await expect.element(drawer().getByRole("alert")).toHaveTextContent("Two rules cover the same folder.");
	await page.getByRole("button", { name: "Remove rule for tmp/", exact: true }).nth(1).click();
	await submit().click();
	await expect.poll(() => api.requests(ResourceService, "createResource")).toHaveLength(1);
	const [request] = api.requests(ResourceService, "createResource");
	expect(request).toMatchObject({
		workspaceId: WORKSPACE,
		environmentId: "env-1",
		name: "uploads",
		type: ResourceType.BUCKET,
		spec: { spec: { case: "bucket", value: { region: EAST, expiryRules: [{ prefix: "tmp/", days: 7 }] } } },
	});
	await expect.poll(() => router.state.location.pathname).toBe(`${base}/resource/res-1`);
	expect(search(router, "env")).toBe("production");
	expect(saved()).toEqual([]);
});

for (const [why, wanted] of [
	["is offline", OFFLINE],
	["has no cluster", "ap-south-1"],
] as const) {
	test(`a default region that ${why} is not picked, and Create asks for one`, async () => {
		const fixture = bucketFixture();
		fixture.api.on(ConfigService, { getConfig: () => ({ ...config, defaultRegion: wanted }) });
		const { api } = await openDraft(fixture);
		await expect.element(page.getByRole("button", { name: `Store in ${REGION}`, exact: true })).toBeVisible();
		await expect.element(drawer().getByRole("button", { pressed: true })).not.toBeInTheDocument();
		await submit().click();
		await expect.element(drawer().getByRole("alert")).toHaveTextContent("Pick a region.");
		expect(api.requests(ResourceService, "createResource")).toHaveLength(0);
	});
}

test("a failed create shows its error in the footer and keeps the draft", async () => {
	const fixture = bucketFixture();
	let failing = true;
	fixture.api.on(ResourceService, {
		createResource: () => {
			if (failing) throw new ConnectError("Storage is unavailable", Code.Unavailable);
			return { resourceId: "res-1" };
		},
	});
	const { router } = await openDraft(fixture);
	await submit().click();
	await expect.element(drawer().getByRole("alert")).toHaveTextContent("Storage is unavailable.");
	await expect.element(submit()).toBeEnabled();
	expect(saved()).toHaveLength(1);
	expect(router.state.location.pathname).toBe(`${base}/resources`);
	failing = false;
	await submit().click();
	await expect.poll(() => router.state.location.pathname).toBe(`${base}/resource/res-1`);
});

test("discarding the draft removes it and closes the drawer", async () => {
	const { router } = await openDraft();
	expect(saved()).toHaveLength(1);
	await page.getByRole("button", { name: "Discard draft", exact: true }).click();
	await page.getByRole("alertdialog").getByRole("button", { name: "Discard draft", exact: true }).click();
	await expect.poll(() => saved()).toEqual([]);
	await expect.poll(() => search(router, "draft")).toBe(null);
});
