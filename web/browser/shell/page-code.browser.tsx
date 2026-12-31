import { expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";

import { pageImporters } from "@/lib/lazy-pages";

import { renderShell } from "./controls-fixture";

function spyOnImporters() {
	const spies = (Object.keys(pageImporters) as (keyof typeof pageImporters)[]).map((name) => {
		const spy = vi.spyOn(pageImporters, name);
		onTestFinished(() => {
			spy.mockRestore();
		});
		return [name, spy] as const;
	});
	return (name: string) => spies.find(([spied]) => spied === name)![1];
}

const sidebar = () => page.elementLocator(document.querySelector('[data-slot="sidebar-content"]')!);

test("opening the shell downloads no page's code, and a sidebar link's page downloads when the pointer reaches it", async () => {
	const importer = spyOnImporters();
	await renderShell();
	const resources = sidebar().getByRole("link", {
		name: "Resources",
		exact: true,
	});
	await expect.element(resources).toBeVisible();
	expect(importer("Resources")).not.toHaveBeenCalled();
	expect(importer("Settings")).not.toHaveBeenCalled();

	await userEvent.hover(resources);
	await expect.poll(() => importer("Resources").mock.calls.length).toBeGreaterThan(0);
	expect(importer("Settings")).not.toHaveBeenCalled();
});

test("keyboard focus on a sidebar link downloads that page's code", async () => {
	const importer = spyOnImporters();
	await renderShell();
	const resources = sidebar().getByRole("link", {
		name: "Resources",
		exact: true,
	});
	await expect.element(resources).toBeVisible();
	(resources.element() as HTMLElement).focus();
	await expect.poll(() => importer("Resources").mock.calls.length).toBeGreaterThan(0);
});

test("highlighting a page in the command palette downloads that page's code", async () => {
	const importer = spyOnImporters();
	await renderShell();
	await page.getByRole("button", { name: "Search and run commands" }).click();
	const input = page.getByRole("combobox", {
		name: "Search resources, pages and actions",
	});
	await userEvent.type(input, "Tokens");
	await expect.poll(() => importer("Tokens").mock.calls.length).toBeGreaterThan(0);
});
