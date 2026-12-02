import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { EntityType, TokenService } from "@gen/loco/token/v1/token_pb";
import { beforeAll, expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { shellApi } from "./controls-api";
import { renderShell } from "./controls-fixture";
import { base } from "./controls-api";
import { showTitlesAsTooltips } from "@/lib/title-tooltip";
beforeAll(showTitlesAsTooltips);
const inViewport = (element: Element) => {
	const box = element.getBoundingClientRect();
	return box.top >= 0 && box.bottom <= innerHeight;
};

test("personal empty state opens creation and Escape restores focus", async () => {
	await renderShell("/tokens?owner=user");
	await expect.element(page.getByRole("heading", { name: "No personal tokens yet", exact: true })).toBeVisible();
	const create = page.getByRole("button", { name: "New token", exact: true }).last();
	await create.click();
	await expect.element(page.getByRole("dialog", { name: "New token", exact: true })).toBeVisible();
	await userEvent.keyboard("{Escape}");
	await expect.element(create).toHaveFocus();
});

test("access picker supports pointer deselection, Enter fallback, empty searches and local Escape", async () => {
	await renderShell("/tokens");
	await page.getByRole("button", { name: "New token", exact: true }).first().click();
	const search = page.getByRole("combobox", { name: "Add a workspace or resource", exact: true });
	search.element().focus();
	await expect.element(search).toHaveAttribute("aria-expanded", "true");
	await search.fill("controls-");
	await expect.element(page.getByText("controls-zeta", { exact: true })).toBeVisible();
	await expect.poll(() => search.element().getAttribute("aria-activedescendant")).toBeTruthy();
	const active = search.element().getAttribute("aria-activedescendant")!;
	await page.elementLocator(document.getElementById(active)!).hover();
	await userEvent.hover(document.body, { position: { x: 0, y: 0 } });
	await expect.poll(() => search.element().getAttribute("aria-activedescendant")).toBeFalsy();
	await userEvent.keyboard("{Enter}");
	await expect.element(page.getByRole("group", { name: /^Level for controls-/ })).toHaveLength(1);
	await expect.element(search).toHaveValue("");
	await search.fill("no matching scope");
	await expect.element(page.getByText("Nothing matches “no matching scope”.", { exact: true })).toBeVisible();
	await userEvent.keyboard("{Escape}");
	await expect.element(search).toHaveAttribute("aria-expanded", "false");
	await expect.element(page.getByRole("dialog")).toBeVisible();
});

for (const [limit, label] of [
	[11, null],
	[10, "9 of 10 used"],
	[9, "Personal limit reached"],
] as const) {
	test(`personal token count at limit ${limit} controls the heading link and creation`, async () => {
		const api = shellApi()
			.on(TokenService, {
				listTokens: () => ({
					tokens: Array.from({ length: 9 }, (_, i) => ({
						id: `token-${i}`,
						name: `limit-display-${i + 1}`,
						entityType: EntityType.USER,
						entityId: "user-owner",
						createdBy: "user-owner",
						expiresAt: timestampFromMs(Date.now() + 86400000),
					})),
				}),
			})
			.on(ConfigService, {
				getConfig: () => ({ countLimits: { tokensPerEntity: limit, orgsPerUser: 10 }, systemRetentionDays: 7 }),
			});
		const result = await renderShell("/tokens?owner=user", api);
		await expect.element(page.getByText("limit-display-1", { exact: true })).toBeVisible();
		const heading = page.getByRole("heading", { name: /^Tokens/ });
		const link = heading.getByRole("link");
		const create = page.getByRole("button", { name: "New token", exact: true }).first();
		if (label === null) await expect.element(link).not.toBeInTheDocument();
		else {
			await expect.element(link).toHaveAccessibleName(label);
			await expect.element(page.getByRole("link", { name: label, exact: true })).toHaveLength(1);
			await expect.poll(() => link.element().getAttribute("href")).toMatch(/\/org\/.*(?:scope=org|\/settings)#s-lim$/);
		}
		if (limit === 9) {
			await expect.element(create).toBeDisabled();
			const reason = "You've reached the limit of 9 personal tokens. Delete one, or ask a Loco admin to raise it.";
			await expect.element(link).toHaveAttribute("title", reason);
			await page.elementLocator(create.element().parentElement!).hover();
			await expect.poll(() => document.querySelector('[data-slot="tooltip-content"]')?.textContent).toBe(reason);
			await userEvent.keyboard("{Escape}");
			await link.click();
			await expect.poll(() => result.router.state.location.hash).toBe("#s-lim");
			const limits = () => page.getByRole("heading", { name: "Limits", exact: true });
			await expect.element(limits()).toBeVisible();
			await expect.poll(() => inViewport(limits().element())).toBe(true);
			const shared = result.router.state.location;
			await result.unmount();
			const restored = await renderShell(shared.pathname + shared.search + shared.hash, api);
			await expect.poll(() => inViewport(limits().element())).toBe(true);
			await restored.router.navigate(`${base}/settings?scope=org#organization-danger`);
			const danger = page.getByRole("heading", { name: "Danger zone", exact: true });
			await expect.poll(() => inViewport(danger.element())).toBe(true);
		} else {
			await expect.element(create).toBeEnabled();
			if (limit === 10) await expect.poll(() => link.element().getAttribute("title")).toBeFalsy();
		}
	});
}
