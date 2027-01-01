import { Code, ConnectError } from "@connectrpc/connect";
import { ResourceService, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";

import { openGroup, renderResource, settingsFixture } from "../settings/settings-fixture";

const ROUTE = "/org/org-1/wks/ws-1/resource/res-1?env=production";
const outputs = [
	{ key: "PRIVATE_HOST", value: "orders", builtIn: true },
	{ key: "PORT", value: "5432", builtIn: true },
	{ key: "LOG_LEVEL", value: "info" },
	{ key: "DATABASE_URL", value: "postgres://u:${{ secrets.ORDERS_PASSWORD }}@orders:5432", connection: true },
	{ key: "ADMIN_URL", value: "http://orders:8080", connection: true },
];

function fixture(listed = outputs) {
	const result = settingsFixture();
	result.state.resource.type = ResourceType.SERVICE;
	result.api.on(ResourceService, {
		listResourceOutputs: () => ({ resources: [{ resourceId: "res-1", resourceSlug: "web", outputs: listed }] }),
	});
	return result;
}

const heading = () => page.getByRole("heading", { name: "Connect", exact: true });

test("a service others connect to gives each reference, its private host and port, and no value", async () => {
	await renderResource(fixture(), { route: ROUTE });
	await expect.element(heading()).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Copy ${{ web.DATABASE_URL }}" })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Copy ${{ web.ADMIN_URL }}" })).toBeVisible();
	await expect.element(page.getByText("Private host", { exact: true })).toBeVisible();
	await expect.element(page.getByText("5432", { exact: true })).toBeVisible();
	await expect.element(page.getByText(/ORDERS_PASSWORD|postgres:\/\//)).not.toBeInTheDocument();
});

test("a service without a connection variable has no Connect section", async () => {
	await renderResource(fixture(outputs.slice(0, 3)), { route: `${ROUTE}&tab=settings` });
	await openGroup("Environment");
	await expect.element(page.getByText("Connection variables", { exact: true })).toBeVisible();
	await page.getByRole("button", { name: "Overview", exact: true }).click();
	await expect
		.element(page.getByRole("button", { name: "Resource settings" }))
		.toHaveAttribute("aria-pressed", "false");
	await expect.element(heading()).not.toBeInTheDocument();
});

test("a failed read of the outputs is said and retried", async () => {
	const result = fixture();
	let failing = true;
	result.api.on(ResourceService, {
		listResourceOutputs: () => {
			if (failing) throw new ConnectError("unavailable", Code.Unavailable);
			return { resources: [{ resourceId: "res-1", resourceSlug: "web", outputs }] };
		},
	});
	await renderResource(result, { route: ROUTE });
	await expect.element(page.getByText("Couldn’t load how to connect", { exact: true })).toBeVisible();
	failing = false;
	await page.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(page.getByRole("button", { name: "Copy ${{ web.DATABASE_URL }}" })).toBeVisible();
});

test("the variables settings list connection variables for others with their secrets hidden", async () => {
	await renderResource(fixture(), {
		route: "/org/org-1/wks/ws-1/resource/res-1?env=production&tab=settings",
	});
	await openGroup("Environment");
	await expect.element(page.getByRole("button", { name: "Copy ${{ web.DATABASE_URL }}" })).toBeVisible();
	const first = page.getByRole("button", { name: /^Copy \$\{\{ web\./ }).first();
	await expect.element(first).toHaveAccessibleName("Copy ${{ web.DATABASE_URL }}");
	await expect.element(page.getByText("postgres://u:••••@orders:5432", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Copy ${{ web.LOG_LEVEL }}" })).not.toBeInTheDocument();
});
