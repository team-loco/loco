import { expect, onTestFinished, test } from "vitest";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { page } from "vitest/browser";
import { base, renderShell, shellApi } from "./controls-fixture";

const openSwitcher = async () => {
	await page.getByTitle("Switch environment", { exact: true }).click();
};

test("the environment switcher creates an environment and its gear edits one", async () => {
	const api = shellApi().on(EnvironmentService, { createEnvironment: () => ({}), updateEnvironment: () => ({}) });
	await renderShell(undefined, api);

	await openSwitcher();
	await page.getByRole("menuitem", { name: "Edit production", exact: true }).click();
	const edit = page.getByRole("dialog", { name: "Edit production", exact: true });
	const name = edit.getByRole("textbox", { name: "Name", exact: true });
	await expect.element(name).toHaveValue("production");
	await name.fill("prod");
	await edit.getByRole("button", { name: "Save", exact: true }).click();
	await expect.poll(() => api.requests(EnvironmentService, "updateEnvironment")).toHaveLength(1);
	expect(api.requests(EnvironmentService, "updateEnvironment")[0]).toMatchObject({
		environmentId: "env-production",
		name: "prod",
	});

	await openSwitcher();
	await page.getByRole("menuitem", { name: "New environment", exact: true }).click();
	const create = page.getByRole("dialog", { name: /^New environment in/ });
	await create.getByRole("textbox", { name: "Name", exact: true }).fill("preview");
	await create.getByRole("button", { name: "Create", exact: true }).click();
	await expect.poll(() => api.requests(EnvironmentService, "createEnvironment")).toHaveLength(1);
	expect(api.requests(EnvironmentService, "createEnvironment")[0]).toMatchObject({ name: "preview" });
});

test("a reader has no gear and a disabled create entry that names the missing access", async () => {
	const api = shellApi().on(TokenService, {
		getScopes: () => ({
			scopes: [{ entityType: EntityType.ORGANIZATION, entityId: "org-1", scope: Scope.READ }],
		}),
	});
	await renderShell(undefined, api);

	await openSwitcher();
	const create = page.getByRole("menuitem", { name: "New environment", exact: true });
	await expect.element(create).toHaveAttribute("aria-disabled", "true");
	await expect.element(create).toHaveAttribute("title", "Requires Write on shared");
	await expect.element(page.getByRole("menuitem", { name: "Edit production", exact: true })).not.toBeInTheDocument();
});

test("the create entry is disabled at the environment limit", async () => {
	const api = shellApi().on(OrgService, {
		getOrgLimits: () => ({ limits: { limits: { environmentsPerWorkspace: 1 } } }),
	});
	await renderShell(undefined, api);

	await openSwitcher();
	const create = page.getByRole("menuitem", { name: "New environment", exact: true });
	await expect.element(create).toHaveAttribute("aria-disabled", "true");
	await expect
		.element(create)
		.toHaveAttribute(
			"title",
			"You've reached the limit of 1 environments in this workspace. Delete one, or ask a Loco admin to raise it.",
		);
});

test("a resource whose id ends in previews keeps the environment switcher and leaves the Previews link inactive", async () => {
	await renderShell(`${base}/resource/previews?env=production`);

	await expect.element(page.getByTitle("Switch environment", { exact: true })).toBeVisible();
	const link = page.getByRole("link", { name: "Previews", exact: true });
	await expect.element(link).toBeVisible();
	await expect.element(link).not.toHaveAttribute("aria-current");
});

test("the open switcher stays by its trigger when the page scrolls", async () => {
	await renderShell();
	const filler = document.createElement("div");
	filler.style.height = "3000px";
	document.querySelector('[data-slot="sidebar-inset"]')?.append(filler);
	onTestFinished(() => {
		filler.remove();
	});
	window.scrollTo({ top: 3000, behavior: "instant" });

	await openSwitcher();
	const trigger = page.getByTitle("Switch environment", { exact: true }).element();
	const item = page.getByRole("menuitem", { name: "production", exact: true });
	await expect.element(item).toBeVisible();
	const gap = () => item.element().getBoundingClientRect().top - trigger.getBoundingClientRect().bottom;
	await expect.poll(gap).toBeGreaterThan(0);

	const opened = gap();
	const scrolled = window.scrollY;
	window.scrollBy({ top: -300, behavior: "instant" });
	// Read before the next frame, which is when a click can land.
	expect(window.scrollY).toBe(scrolled - 300);
	expect(gap()).toBe(opened);
});
