import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { ResourceService, ResourceType, VolumeOrder } from "@gen/loco/resource/v1/resource_pb";
import { DashboardWidgetSchema } from "@gen/loco/user/v1/preferences_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { dashboardApi, desktop, setup } from "./dashboard-fixture";

const widget = create(DashboardWidgetSchema, {
	id: "volumes",
	width: 24,
	height: 12,
	settings: { case: "volumes", value: {} },
});

const volume = (name: string, used?: number) => ({
	resourceId: `res-${name}`,
	name,
	sizeGib: 10,
	usage:
		used === undefined
			? undefined
			: { resourceId: `res-${name}`, usedBytes: BigInt(used) << 30n, capacityBytes: 10n << 30n },
});

const pgdata = {
	...volume("pgdata", 9),
	usedBy: { resourceId: "res-0", resourceName: "Postgres", resourceType: ResourceType.SERVICE },
};

function fakeApi() {
	const api = dashboardApi().on(ResourceService, {
		listVolumes: ({ pageToken }) =>
			pageToken === ""
				? { volumes: [pgdata, volume("cache", 5), volume("spare")], nextPageToken: "next" }
				: { volumes: [volume("cache", 5), volume("archive", 1)] },
	});
	api.preferences.dashboards.set("env-1", [widget]);
	return api;
}

const table = () => page.getByRole("table", { name: "Volumes", exact: true });
const row = (name: string) => table().getByRole("row").filter({ hasText: name });

test("lists each volume with what holds it and how full it is", async () => {
	await setup("dashboard", desktop, fakeApi());
	await expect.element(row("pgdata")).toMatchTextContent(/Postgres.*9 GiB.*10 GiB.*90%/);
	await expect.element(row("pgdata").getByRole("img", { name: "Nearly full" })).toBeInTheDocument();
	await expect.element(row("cache")).toMatchTextContent(/Not attached.*50%/);
	await expect.element(row("cache").getByRole("img", { name: "Nearly full" })).not.toBeInTheDocument();
	await expect.element(row("spare")).toMatchTextContent("Not measured");
});

test("warns exactly when the percentage shown reaches 85", async () => {
	const api = fakeApi().on(ResourceService, {
		listVolumes: () => ({
			volumes: [
				{ ...volume("almost", 0), usage: { usedBytes: 846n, capacityBytes: 1000n } },
				{ ...volume("full", 0), usage: { usedBytes: 850n, capacityBytes: 1000n } },
			],
		}),
	});
	await setup("dashboard", desktop, api);
	await expect.element(row("almost")).toMatchTextContent("84%");
	await expect.element(row("almost").getByRole("img", { name: "Nearly full" })).not.toBeInTheDocument();
	await expect.element(row("full")).toMatchTextContent("85%");
	await expect.element(row("full").getByRole("img", { name: "Nearly full" })).toBeInTheDocument();
});

test("marks a volume being deleted", async () => {
	const api = fakeApi().on(ResourceService, {
		listVolumes: () => ({ volumes: [{ ...volume("old", 1), deleteAfter: timestampFromMs(Date.now() + 3_600_000) }] }),
	});
	await setup("dashboard", desktop, api);
	await expect.element(row("old")).toMatchTextContent("Deleting");
});

test("asks the server for the order of the column picked, fullest first until one is", async () => {
	const api = fakeApi();
	await setup("dashboard", desktop, api);
	const last = () => {
		const { orderBy, descending } = api.requests(ResourceService, "listVolumes").at(-1)!;
		return { orderBy, descending };
	};
	await expect.element(row("pgdata")).toBeVisible();
	expect(last()).toEqual({ orderBy: VolumeOrder.USAGE, descending: true });
	for (const [column, orderBy, descending] of [
		["Volume", VolumeOrder.NAME, false],
		["Attached to", VolumeOrder.ATTACHED_TO, false],
		["Used", VolumeOrder.USED, true],
		["Size", VolumeOrder.SIZE, true],
		["Usage", VolumeOrder.USAGE, true],
		["Usage", VolumeOrder.USAGE, false],
	] as const) {
		await table().getByRole("columnheader", { name: column, exact: true }).getByRole("button").click();
		await expect.poll(last).toEqual({ orderBy, descending });
	}
});

test("loads the volumes past the first page, each once", async () => {
	await setup("dashboard", desktop, fakeApi());
	await page.getByRole("button", { name: "Load more", exact: true }).click();
	await expect.element(row("archive")).toMatchTextContent("10%");
	expect(table().getByRole("row").filter({ hasText: "cache" }).elements()).toHaveLength(1);
	await expect.element(page.getByRole("button", { name: "Load more", exact: true })).not.toBeInTheDocument();
});

test("a row opens the volume and its holder opens the resource", async () => {
	const { router } = await setup("dashboard", desktop, fakeApi());
	await expect
		.element(row("pgdata").getByRole("link", { name: "Postgres" }))
		.toHaveAttribute("href", "/org/org-1/wks/wks-1/resource/res-0?env=production");
	await row("cache").getByRole("cell").first().click();
	await expect.poll(() => router.state.location.pathname).toBe("/org/org-1/wks/wks-1/resource/res-cache");
});

test("says so when the volumes cannot be read", async () => {
	const api = fakeApi().on(ResourceService, {
		listVolumes: () => {
			throw new ConnectError("telemetry is unreachable", Code.Unavailable);
		},
	});
	await setup("dashboard", desktop, api);
	await expect.element(page.getByText("Couldn’t load the volumes")).toBeVisible();
});
