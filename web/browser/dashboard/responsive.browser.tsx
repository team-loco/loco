import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { lastName, longName, setup, views } from "./dashboard-fixture";

test("at 390px a mouse wheel reaches the last row actions and opens that resource activity", async () => {
	const { router } = await setup();
	const table = page.getByRole("table", { name: "Resources", exact: true });
	const action = table.getByRole("button", { name: /^Actions for / }).last();
	await expect.element(action).toHaveAccessibleName(`Actions for ${lastName}`);
	const scroller = table.element().parentElement;
	if (scroller === null) throw new Error("The resource table has no scroll container");
	await userEvent.wheel(table, { delta: { x: 2000, y: 0 } });
	await expect.poll(() => scroller.scrollLeft).toBeGreaterThan(0);
	await expect.poll(() => scroller.scrollLeft >= scroller.scrollWidth - scroller.clientWidth - 1).toBe(true);
	await action.click();
	const menu = page.getByRole("menu");
	await expect.element(menu.getByText(lastName, { exact: true })).toBeVisible();
	await menu.getByRole("menuitem", { name: "View events", exact: true }).click();
	await expect.element(page.getByRole("dialog", { name: `${lastName} activity`, exact: true })).toBeVisible();
	expect(new URLSearchParams(router.state.location.search).get("activity")).toBe(lastName);
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByRole("dialog", { name: `${lastName} activity`, exact: true })).not.toBeInTheDocument();
	expect(new URLSearchParams(router.state.location.search).has("activity")).toBe(false);
});

test("at 390px a resource name reveals its full text in a tooltip", async () => {
	await setup("resources");
	await page.getByRole("table").getByText(longName, { exact: true }).first().hover();
	await expect.poll(() => document.querySelector('[data-slot="tooltip-content"]')?.textContent).toBe(longName);
	const tooltip = document.querySelector('[data-slot="tooltip-content"]');
	if (tooltip === null) throw new Error("The resource name tooltip did not open");
	await expect.element(page.elementLocator(tooltip)).toBeVisible();
});

test("pages stay within the viewport and overflowing tables reveal their last header at phone and zoom widths", async () => {
	for (const viewport of [
		[360, 800],
		[390, 844],
		[853, 533],
	] as const) {
		for (const view of ["dashboard", "resources", "resource", "audit"] as const) {
			const rendered = await setup(view, viewport);
			const context = `${view} at ${String(viewport[0])}×${String(viewport[1])}`;
			try {
				await expect.element(page.getByRole("table", { name: views[view].table, exact: true })).toBeVisible();
				await expect
					.poll(() => document.documentElement.scrollWidth, {
						message: `${context}: page scrolls sideways`,
					})
					.toBeLessThanOrEqual(window.innerWidth);
				const scrollers = [...document.querySelectorAll<HTMLElement>('[data-slot="data-table"]')].filter(
					(container) => container.scrollWidth > container.clientWidth + 1,
				);
				expect(scrollers.length, `${context}: fixture must overflow a table`).toBeGreaterThan(0);
				for (const container of scrollers) {
					const lastHeader = container.querySelector<HTMLElement>("thead th:last-child");
					if (lastHeader === null) throw new Error(`${context}: table has no last header`);
					await userEvent.wheel(page.elementLocator(container), {
						delta: { x: container.scrollWidth, y: 0 },
					});
					await expect
						.poll(() => container.scrollLeft, {
							message: `${context}: wheel must scroll the table`,
						})
						.toBeGreaterThan(0);
					await expect.poll(() => container.scrollLeft >= container.scrollWidth - container.clientWidth - 1).toBe(true);
					await expect
						.poll(
							() => {
								const header = lastHeader.getBoundingClientRect();
								const bounds = container.getBoundingClientRect();
								const startsInside = header.left >= bounds.left - 1;
								const endsInside = header.right <= bounds.right + 1;
								return startsInside && endsInside;
							},
							{
								message: `${context}: last table header must be fully reachable`,
							},
						)
						.toBe(true);
				}
			} finally {
				await rendered.unmount();
				rendered.queryClient.clear();
				localStorage.clear();
			}
		}
	}
});
