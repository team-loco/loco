import type { MessageInitShape } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { ConfigService, type GetConfigResponseSchema } from "@gen/loco/config/v1/config_pb";
import { RegionAvailability, ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { draftsKey } from "@/lib/drafts";

import { dashboardApi, desktop, setup } from "./dashboard-fixture";

function saveDraft(type: "bucket" | "volume", name: string, region?: string) {
	localStorage.setItem(
		draftsKey("org-1", "wks-1", "env-1"),
		JSON.stringify([
			{
				id: `draft-${name}`,
				type,
				name,
				slug: name,
				createdMs: Date.now(),
				edits: region === undefined ? {} : { region },
			},
		]),
	);
}

const regions = (volumes: boolean, availability = RegionAvailability.AVAILABLE) => ({
	regions: [{ region: "us-va-1", availability, volumes }],
});

const draftRow = () => page.getByRole("row").filter({ hasText: "spare" });

for (const [when, type, listed, shown] of [
	["a volume draft lists its region", "volume", regions(true), true],
	["a volume draft lists no region that can't hold volumes", "volume", regions(false), false],
	["a bucket draft lists its region", "bucket", regions(false), true],
	["a bucket draft lists no region that is offline", "bucket", regions(true, RegionAvailability.OFFLINE), false],
] as const) {
	test(when, async () => {
		saveDraft(type, "spare", "us-va-1");
		const api = dashboardApi().on(ResourceService, { listRegions: () => listed });
		await setup("resources", desktop, api);
		await expect.element(draftRow()).toBeVisible();
		await expect.poll(() => api.requests(ResourceService, "listRegions").length).toBeGreaterThan(0);
		if (shown) await expect.element(draftRow()).toMatchTextContent("us-va-1");
		else await expect.element(draftRow()).not.toMatchTextContent("us-va-1");
	});
}

test("a draft keeps its chosen region when the regions can't be read", async () => {
	saveDraft("volume", "spare", "us-va-1");
	const api = dashboardApi().on(ResourceService, {
		listRegions: () => {
			throw new ConnectError("unavailable", Code.Unavailable);
		},
	});
	await setup("resources", desktop, api);
	await expect.element(draftRow()).toMatchTextContent("us-va-1");
});

for (const [when, volumeBackups, sentence] of [
	["with backups", true, "This region backs up volumes once a day."],
	["without backups", false, "This region makes no backups, so you have to back the data up yourself."],
] as const) {
	test(`the volume form says what a region ${when} does`, async () => {
		saveDraft("volume", "spare", "us-va-1");
		const listed = { regions: [{ ...regions(true).regions[0]!, volumeBackups }] };
		const api = dashboardApi().on(ResourceService, { listRegions: () => listed });
		await setup("resources", desktop, api, "?env=production&draft=draft-spare");
		await expect.element(page.getByText(sentence, { exact: true })).toBeVisible();
	});
}

test("the volume form says nothing about backups when the regions can't be read", async () => {
	saveDraft("volume", "spare", "us-va-1");
	const api = dashboardApi().on(ResourceService, {
		listRegions: () => {
			throw new ConnectError("unavailable", Code.Unavailable);
		},
	});
	await setup("resources", desktop, api, "?env=production&draft=draft-spare");
	await expect.element(page.getByRole("button", { name: "Retry", exact: true })).toBeVisible();
	await expect.element(page.getByText("backups", { exact: false })).not.toBeInTheDocument();
});

const noResources = { listWorkspaceResources: () => ({ resources: [], totalCount: 0 }) };

test("a region filter shows the drafts in that region", async () => {
	saveDraft("volume", "spare", "us-va-1");
	const api = dashboardApi().on(ResourceService, { ...noResources, listRegions: () => regions(true) });
	await setup("resources", desktop, api, "?env=production&region=us-va-1");
	await expect.element(draftRow()).toBeVisible();
});

test("a region filter finds no match only once a draft's default region is known", async () => {
	saveDraft("volume", "spare");
	const api = dashboardApi();
	const config = api.hold<MessageInitShape<typeof GetConfigResponseSchema>>();
	api
		.on(ConfigService, { getConfig: async () => await config.response })
		.on(ResourceService, { ...noResources, listRegions: () => regions(true) });
	await setup("resources", desktop, api, "?env=production&region=us-va-1");
	await expect.poll(() => api.requests(ResourceService, "listWorkspaceResources").length).toBeGreaterThan(0);
	const noMatch = page.getByText("No resources match", { exact: false });
	await expect.element(noMatch).not.toBeInTheDocument();
	config.release({ defaultRegion: "us-va-1" });
	await expect.element(draftRow()).toBeVisible();
});
