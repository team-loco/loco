import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { EntityType, TokenService } from "@gen/loco/token/v1/token_pb";
import { beforeAll, expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { base, renderShell, shellApi } from "./controls-fixture";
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

async function renderTokenLimit(limit: number) {
	const api = shellApi()
		.on(TokenService, {
			listTokens: () => ({
				tokens: Array.from({ length: 9 }, (_, i) => ({
					id: `token-${i}`,
					name: `limit-display-${i + 1}`,
					entityType: EntityType.USER,
					entityId: "user-1",
					createdBy: "user-1",
					expiresAt: timestampFromMs(Date.now() + 86400000),
				})),
			}),
		})
		.on(ConfigService, {
			getConfig: () => ({ countLimits: { tokensPerEntity: limit, orgsPerUser: 10 }, systemRetentionDays: 7 }),
		});
	const result = await renderShell("/tokens?owner=user", api);
	await expect.element(page.getByText("limit-display-1", { exact: true })).toBeVisible();
	return result;
}
const limitLink = () => page.getByRole("heading", { name: /^Tokens/ }).getByRole("link");
const newToken = () => page.getByRole("button", { name: "New token", exact: true }).first();
async function expectLimitLink(label: string) {
	await expect.element(limitLink()).toHaveAccessibleName(label);
	await expect.element(page.getByRole("link", { name: label, exact: true })).toHaveLength(1);
	await expect
		.poll(() => limitLink().element().getAttribute("href"))
		.toMatch(/\/org\/.*(?:scope=org|\/settings)#s-lim$/);
}

test("personal token count below the warning threshold has no heading link", async () => {
	await renderTokenLimit(11);
	await expect.element(limitLink()).not.toBeInTheDocument();
	await expect.element(newToken()).toBeEnabled();
});

test("personal token count near the limit links to limits and allows creation", async () => {
	await renderTokenLimit(10);
	await expectLimitLink("9 of 10 used");
	await expect.element(newToken()).toBeEnabled();
	await expect.poll(() => limitLink().element().getAttribute("title")).toBeFalsy();
});

test("personal token count at the limit explains blocked creation and restores shared settings anchors", async () => {
	const result = await renderTokenLimit(9);
	await expectLimitLink("Personal limit reached");
	await expect.element(newToken()).toBeDisabled();
	const reason = "You've reached the limit of 9 personal tokens. Delete one, or ask a Loco admin to raise it.";
	await expect.element(limitLink()).toHaveAttribute("title", reason);
	await page.elementLocator(newToken().element().parentElement!).hover();
	await expect.poll(() => document.querySelector('[data-slot="tooltip-content"]')?.textContent).toBe(reason);
	await userEvent.keyboard("{Escape}");
	await limitLink().click();
	await expect.poll(() => result.router.state.location.hash).toBe("#s-lim");
	const limits = () => page.getByRole("heading", { name: "Limits", exact: true });
	await expect.element(limits()).toBeVisible();
	await expect.poll(() => inViewport(limits().element())).toBe(true);
	const shared = result.router.state.location;
	await result.unmount();
	const restored = await renderShell(shared.pathname + shared.search + shared.hash, result.api);
	await expect.poll(() => inViewport(limits().element())).toBe(true);
	await restored.router.navigate(`${base}/settings?scope=org#organization-danger`);
	const danger = page.getByRole("heading", { name: "Danger zone", exact: true });
	await expect.poll(() => inViewport(danger.element())).toBe(true);
});
