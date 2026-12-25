import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { ResourceSchema, ResourceService, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { onTestFinished, expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { ServiceMap } from "@/pages/ServiceMap";

import { base, dashboardApi, desktop, setup } from "../dashboard/dashboard-fixture";
import { renderConsole } from "../fixture";

const service = (slug: string, regions: string[]) =>
	create(ResourceSchema, {
		id: `res-${slug}`,
		workspaceId: "wks-1",
		slug,
		name: slug,
		type: ResourceType.SERVICE,
		environments: [
			{
				environmentId: "env-1",
				spec: {
					spec: {
						case: "service",
						value: { regions: Object.fromEntries(regions.map((region) => [region, { enabled: true }])) },
					},
				},
			},
		],
	});

const WEB = service("web", ["us-ca-1", "eu-de-1"]);
const API = service("api", ["us-ca-1"]);
const LINE = "web reads variables from api";

const reading = (key: string) => ({
	resources: [
		{ resourceSlug: "api", usedBy: [{ resourceSlug: "web", references: [{ variable: "API_URL", key }] }] },
		{ resourceSlug: "web" },
	],
});

function mapApi(key = "PUBLIC_URL", resources = [WEB, API]) {
	return dashboardApi().on(ResourceService, {
		listWorkspaceResources: () => ({ resources }),
		listResourceOutputs: () => reading(key),
	});
}

async function openMap(api = mapApi()) {
	await page.viewport(desktop[0], desktop[1]);
	onTestFinished(async () => {
		await page.viewport(1280, 720);
	});
	return await renderConsole(<ServiceMap />, {
		api,
		route: `${base}/map?env=production`,
		path: "/org/:orgId/wks/:workspaceId/map",
	});
}

const box = (name: string) => page.getByRole("button", { name: `${name}, Service`, exact: true });
const lines = (kind: string) => document.querySelectorAll(`[data-line="${kind}"]`).length;

/** A level line has no height to point at, so the keyboard opens it. */
async function openLine(name: string | RegExp) {
	const line = page.getByRole("button", { name });
	await expect.element(line).toBeInTheDocument();
	(line.element() as SVGElement).focus();
	await userEvent.keyboard("{Enter}");
}

test("a box opens its connections with the variables that read them", async () => {
	const { api } = await openMap();
	await expect.element(box("web")).toBeVisible();
	await expect.poll(() => lines("reference")).toBe(1);
	await box("web").click();
	const downstream = page.getByRole("region", { name: "Downstream" });
	await expect.element(downstream.getByRole("button", { name: "api" })).toBeVisible();
	await expect.element(downstream.getByRole("listitem")).toHaveTextContent("API_URL reads PUBLIC_URL");
	await downstream.getByRole("button", { name: "api" }).click();
	const upstream = page.getByRole("region", { name: "Upstream" });
	await expect.element(upstream.getByRole("button", { name: "web" })).toBeVisible();
	expect(api.requests(ResourceService, "getResourceEnv")).toHaveLength(0);
});

test("a private address the caller's region cannot reach is flagged", async () => {
	await openMap(mapApi("PRIVATE_URL"));
	await expect.poll(() => lines("unresolved")).toBe(1);
	await expect.element(page.getByText("Can’t resolve in a region", { exact: true })).toBeVisible();
	await openLine(`${LINE}, can’t resolve in eu-de-1`);
	const details = page.getByRole("dialog");
	await expect.element(details.getByText("eu-de-1", { exact: true })).toBeVisible();
	await expect.element(details.getByRole("listitem")).toHaveTextContent("API_URL reads PRIVATE_URL");
});

test("filtering and picking a region count the matching resources", async () => {
	await openMap();
	const filter = page.getByRole("textbox", { name: "Filter resources" });
	const count = page.getByText("1 of 2", { exact: true });
	await filter.fill("web");
	await expect.element(count).toBeVisible();
	await filter.fill("");
	await expect.element(count).not.toBeInTheDocument();
	await page.getByRole("button", { name: "eu-de-1", exact: true }).click();
	await expect.element(count).toBeVisible();
});

test("resources with no references are drawn with how to make one", async () => {
	await openMap(mapApi().on(ResourceService, { listResourceOutputs: () => ({}) }));
	await expect.element(box("api")).toBeVisible();
	await expect.element(page.getByText("No references yet.", { exact: false })).toBeVisible();
	expect(lines("reference")).toBe(0);
});

test("an environment with no resources says so", async () => {
	await openMap(mapApi("PUBLIC_URL", []));
	await expect.element(page.getByText("No resources in", { exact: false })).toBeVisible();
});

test("a failed read of the references can be retried", async () => {
	let fail = true;
	await openMap(
		mapApi().on(ResourceService, {
			listResourceOutputs: () => {
				if (fail) throw new ConnectError("database offline", Code.Internal);
				return reading("PUBLIC_URL");
			},
		}),
	);
	const retry = page.getByRole("button", { name: "Retry", exact: true });
	await expect.element(retry).toBeVisible();
	fail = false;
	await retry.click();
	await expect.element(box("web")).toBeVisible();
});

test("the dashboard widget draws the map and links to it", async () => {
	await setup("dashboard", desktop, mapApi());
	await expect.element(page.getByRole("heading", { name: "Service map" })).toBeVisible();
	await expect.element(box("web")).toBeVisible();
	await expect.poll(() => lines("reference")).toBe(1);
	await expect
		.element(page.getByRole("link", { name: "Open map" }))
		.toHaveAttribute("href", `${base}/map?env=production`);
});

test("a map wider than its widget says there is more to the right", async () => {
	const chain = ["a", "b", "c", "d"];
	const api = mapApi(
		"PUBLIC_URL",
		chain.map((slug) => service(slug, ["us-ca-1"])),
	).on(ResourceService, {
		listResourceOutputs: () => ({
			resources: chain.slice(1).map((slug, i) => ({ resourceSlug: slug, usedBy: [{ resourceSlug: chain[i]! }] })),
		}),
	});
	await setup("dashboard", [390, 844], api);
	const more = page.getByRole("img", { name: "More of the map to the right" });
	await expect.element(more).toBeVisible();
	await page.viewport(desktop[0], desktop[1]);
	await expect.element(more).not.toBeInTheDocument();
});
