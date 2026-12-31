import { create } from "@bufbuild/protobuf";
import { onlineManager } from "@tanstack/react-query";
import { expect, onTestFinished, test } from "vitest";
import { page } from "vitest/browser";

import { OrgPersonSchema, OrgService } from "@gen/loco/org/v1/org_pb";
import { WebhookService } from "@gen/loco/webhook/v1/webhook_pb";
import { base, renderShell, shellApi } from "./controls-fixture";

const member = create(OrgPersonSchema, {
	person: {
		case: "member",
		value: {
			user: { id: "user-1", name: "Olivia Owner" },
			scopes: ["read", "write", "admin"],
		},
	},
});
const api = () =>
	shellApi()
		.on(OrgService, {
			listOrgPeople: () => ({
				people: [member],
				memberCount: 1,
				totalCount: 1,
			}),
		})
		.on(WebhookService, {
			listWebhooks: () => ({
				webhooks: [{ id: "hook-1", url: "https://hooks.invalid/loco" }],
			}),
		});

const notice = () => page.getByRole("status").filter({ hasText: "You’re offline" });

/** Loads Resources, goes offline, then opens `to`, a page whose data is not cached. */
async function openWhileOffline(to: string) {
	const shell = await renderShell(`${base}/resources?env=production`, api());
	await expect.element(page.getByRole("table", { name: "Services", exact: true })).toBeVisible();
	onlineManager.setOnline(false);
	onTestFinished(() => {
		onlineManager.setOnline(true);
	});
	await expect.element(notice()).toBeVisible();
	await shell.router.navigate(to);
}

const reconnect = async () => {
	onlineManager.setOnline(true);
	await expect.element(notice()).not.toBeInTheDocument();
};

test("Team tells the person they are offline, shows no count, and loads on reconnect", async () => {
	await openWhileOffline("/org/org-1/team");
	await expect.element(page.getByRole("heading", { name: "Team", exact: true })).toBeVisible();
	await expect.element(page.getByText("Olivia Owner")).not.toBeInTheDocument();
	const pager = page.getByRole("group", { name: "Rows per page" });
	await expect.element(pager).toBeVisible();
	expect(pager.element().closest("[data-slot=pager]")?.firstElementChild?.textContent).toBe("");
	await reconnect();
	await expect.element(page.getByText("Olivia Owner")).toBeVisible();
});

test("Webhooks tells the person they are offline and loads on reconnect", async () => {
	await openWhileOffline(`${base}/webhooks`);
	await expect.element(page.getByText("hooks.invalid")).not.toBeInTheDocument();
	await reconnect();
	await expect.element(page.getByText("hooks.invalid")).toBeVisible();
});

test("Settings tells the person they are offline and loads on reconnect", async () => {
	await openWhileOffline("/org/org-1/settings?scope=org");
	await expect.element(page.getByRole("heading", { name: "Limits" })).not.toBeInTheDocument();
	await reconnect();
	await expect.element(page.getByRole("heading", { name: "Limits" })).toBeVisible();
});

test("Resources tells the person they are offline and loads on reconnect", async () => {
	const shell = await renderShell("/org/org-1/team", api());
	await expect.element(page.getByText("Olivia Owner")).toBeVisible();
	onlineManager.setOnline(false);
	onTestFinished(() => {
		onlineManager.setOnline(true);
	});
	await shell.router.navigate(`${base}/resources?env=production`);
	await expect.element(notice()).toBeVisible();
	await expect.element(page.getByRole("table", { name: "Services", exact: true })).not.toBeInTheDocument();
	await reconnect();
	await expect.element(page.getByRole("table", { name: "Services", exact: true })).toBeVisible();
});
