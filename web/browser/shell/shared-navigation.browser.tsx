import { expect, onTestFinished, test } from "vitest";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { DeploymentService, DeploymentStatus, PlacementStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { page, userEvent } from "vitest/browser";
import { base, environmentId, resources, shellApi } from "./controls-fixture";
import { renderShell } from "./controls-fixture";

const sidebar = () => page.elementLocator(document.querySelector('[data-slot="sidebar-content"]')!);

test("activity cards distinguish an active rollout from completed readiness and duration", async () => {
	const now = Date.now();
	const api = shellApi().on(DeploymentService, {
		listDeployments: () => ({
			deployments: [
				{
					id: "dep-0",
					resourceId: resources[0]!.id,
					environmentId,
					status: DeploymentStatus.RUNNING,
					createdAt: timestampFromMs(now - 8 * 60_000),
					startedAt: timestampFromMs(now - 8 * 60_000 + 16_000),
					completedAt: timestampFromMs(now - 7 * 60_000),
					placements: [{ region: "us-ca-1", status: PlacementStatus.RUNNING, desiredReplicas: 1 }],
				},
				{
					id: "dep-active",
					resourceId: resources[0]!.id,
					environmentId,
					status: DeploymentStatus.DEPLOYING,
					createdAt: timestampFromMs(now - 60_000),
					placements: [{ region: "us-ca-1", status: PlacementStatus.DEPLOYING, desiredReplicas: 1 }],
				},
			],
		}),
	});
	await renderShell(`${base}?env=production`, api);
	await page.getByRole("button", { name: "Workspace activity, 0 active", exact: true }).click();
	const drawer = page.getByRole("dialog", { name: "Workspace activity", exact: true });
	const cards = drawer.getByRole("listitem");
	await expect.element(cards).toHaveLength(2);
	await expect.element(cards.nth(0)).toMatchTextContent("Deploying");
	await expect.element(cards.nth(0)).toMatchTextContent("Deploy replicas");
	await expect.element(cards.nth(1)).toMatchTextContent("Deployed");
	await expect.element(cards.nth(1)).toMatchTextContent("1 of 1 ready");
	await expect.element(cards.nth(1).getByText("7m ago", { exact: true })).toBeVisible();
	await expect.element(cards.nth(1).getByText("took 16s", { exact: true })).toBeVisible();
	await expect
		.element(cards.nth(0).getByRole("link", { name: "Open controls-pilot", exact: true }))
		.toHaveAttribute("href", `${base}/resource/${resources[0]!.id}`);
	await userEvent.keyboard("{Escape}");
});

test("activity restores focus and shell navigation keeps workspace links, current destinations and keyboard activation", async () => {
	const { router } = await renderShell();
	const activity = page.getByRole("button", { name: "Workspace activity, 0 active", exact: true });
	await activity.click();
	const drawer = page.getByRole("dialog", { name: "Workspace activity", exact: true });
	await expect.element(drawer).toMatchTextContent("Nothing here yet.");
	await expect.element(drawer.getByRole("button", { name: "Warnings", exact: true })).toBeVisible();
	await expect.element(drawer.getByRole("button", { name: "Resource", exact: true })).toBeVisible();
	await drawer.getByRole("button", { name: "Close workspace activity", exact: true }).click();
	await expect.element(drawer).not.toBeInTheDocument();
	await expect.element(activity).toHaveFocus();
	for (const name of ["Resources", "Dashboard"]) {
		const link = sidebar().getByRole("link", { name, exact: true });
		await link.click();
		await expect.element(link).toHaveAttribute("aria-current", "page");
	}
	await page.getByTitle("Switch workspace", { exact: true }).click();
	await page.getByRole("menuitem", { name: "Settings for shared", exact: true }).click();
	expect(router.state.location.pathname).toBe(`${base}/settings`);
	await expect.element(page.getByRole("textbox", { name: "Name", exact: true })).toBeVisible();
	await expect
		.poll(() => {
			window.scrollTo(0, document.documentElement.scrollHeight);
			return scrollY;
		})
		.toBeGreaterThan(0);
	let gap: string | null = null;
	const observer = new MutationObserver(() => {
		const nav = document.querySelector('[data-slot="sidebar-content"]');
		if (nav && !(nav.querySelector('a[href*="/resources"]') && nav.querySelector('a[href*="/secrets"]')))
			gap = nav.textContent;
	});
	observer.observe(document.body, { childList: true, subtree: true, attributes: true });
	onTestFinished(() => {
		observer.disconnect();
	});
	const team = sidebar().getByRole("link", { name: "Team", exact: true });
	await team.click();
	await expect.element(team).toHaveAttribute("aria-current", "page");
	expect(gap).toBeNull();
	await expect.poll(() => scrollY).toBe(0);
	await sidebar().getByRole("link", { name: "Dashboard", exact: true }).click();
	const resourcesLink = sidebar().getByRole("link", { name: "Resources", exact: true });
	resourcesLink.element().focus();
	await userEvent.keyboard("{Enter}");
	await expect.element(resourcesLink).toHaveAttribute("aria-current", "page");
	expect(router.state.location.pathname).toBe(`${base}/resources`);
	await activity.hover();
	await activity.click();
	await userEvent.keyboard("{Escape}");
	await expect.element(drawer).not.toBeInTheDocument();
});

test("the phone sidebar closes after navigation", async () => {
	const { router } = await renderShell();
	await page.viewport(390, 844);
	await page
		.elementLocator(document.querySelector('[data-slot="top-bar"]')!)
		.getByRole("button", { name: "Open sidebar", exact: true })
		.click();
	const sheet = page.getByRole("dialog", { name: "Sidebar", exact: true });
	await expect.element(sheet).toBeVisible();
	await sheet.getByRole("link", { name: "Resources", exact: true }).click();
	await expect.poll(() => router.state.location.pathname).toBe(`${base}/resources`);
	await expect.element(sheet).not.toBeInTheDocument();
});

test("a resource named like a page leaves that page's link inactive", async () => {
	for (const [slug, name] of [
		["secrets", "Secrets"],
		["webhooks", "Webhooks"],
		["team", "Team"],
	] as const) {
		await renderShell(`${base}/resource/${slug}?env=production`);
		const link = sidebar().getByRole("link", { name, exact: true });
		await expect.element(link).toBeVisible();
		await expect.element(link).not.toHaveAttribute("aria-current");
	}
});
