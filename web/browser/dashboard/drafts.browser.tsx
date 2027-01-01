import { Code, ConnectError } from "@connectrpc/connect";
import { RegionAvailability, ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { draftsKey } from "@/lib/drafts";

import { dashboardApi, desktop, setup } from "./dashboard-fixture";

function saveDraft(type: "bucket" | "volume", name: string, region: string) {
	localStorage.setItem(
		draftsKey("org-1", "wks-1", "env-1"),
		JSON.stringify([{ id: `draft-${name}`, type, name, slug: name, createdMs: Date.now(), edits: { region } }]),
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
