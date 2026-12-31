import { expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";

import { pageForAddress, pageImporters } from "@/lib/lazy-pages";

import { AppRoutes } from "@/App";
import { AuthProvider } from "@/auth/AuthProvider";
import { ThemeProvider } from "@/lib/ThemeProvider";

import { renderApp } from "../fixture";
import { base, renderShell, shellApi } from "./controls-fixture";

// The browser reports a data-saving connection, so the idle download of the other pages stays off.
function saveData() {
	Object.defineProperty(navigator, "connection", { value: { saveData: true }, configurable: true });
	onTestFinished(() => {
		Reflect.deleteProperty(navigator, "connection");
	});
}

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
	saveData();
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
	saveData();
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
	saveData();
	const importer = spyOnImporters();
	await renderShell();
	await page.getByRole("button", { name: "Search and run commands" }).click();
	const input = page.getByRole("combobox", {
		name: "Search resources, pages and actions",
	});
	await userEvent.type(input, "Tokens");
	await expect.poll(() => importer("Tokens").mock.calls.length).toBeGreaterThan(0);
});

test("a click on a page whose code is still downloading shows the page placeholder, then the page", async () => {
	saveData();
	const real = await import("@/pages/Resources");
	let release = () => {};
	const gate = new Promise<void>((resolve) => {
		release = resolve;
	});
	const spy = vi.spyOn(pageImporters, "Resources").mockImplementation(async () => {
		await gate;
		return real;
	});
	onTestFinished(() => {
		spy.mockRestore();
	});
	localStorage.setItem("loco:active-org:v1", "org-acme-12345678");
	localStorage.setItem("loco:active-workspace:v1", "wks-shared");
	await page.viewport(1280, 900);
	history.replaceState(null, "", `${base}?env=production`);
	await renderApp(
		<AuthProvider>
			<ThemeProvider>
				<AppRoutes />
			</ThemeProvider>
		</AuthProvider>,
		{ api: shellApi(), route: `${base}?env=production`, path: "*" },
	);
	const link = sidebar().getByRole("link", { name: "Resources", exact: true });
	await expect.element(link).toBeVisible();
	await expect.poll(() => document.querySelector('[data-slot="page-loader"]')).toBeNull();
	// A bare click, with no pointer movement before it, as a tap or a shortcut gives.
	(link.element() as HTMLElement).click();
	await expect.poll(() => document.querySelector('[data-slot="page-loader"]') !== null).toBe(true);
	release();
	await expect.element(page.getByRole("table", { name: "Services", exact: true })).toBeVisible();
	expect(document.querySelector('[data-slot="page-loader"]')).toBeNull();
});

test("an address maps to the page that renders it, the system audit log to Audit and the rest of the system area to System", () => {
	expect(pageForAddress("/org/o/wks/w/resource/r?env=production#logs")).toBe("Resource");
	expect(pageForAddress("/org/o/wks/w")).toBe("Dashboard");
	expect(pageForAddress("/org/o/settings")).toBe("Settings");
	expect(pageForAddress("/system/audit")).toBe("Audit");
	expect(pageForAddress("/system/clusters/c1")).toBe("System");
	expect(pageForAddress("/nowhere")).toBeNull();
});

test("the other pages download after the opened page has settled, and not on a data-saving connection", async () => {
	const order: string[] = [];
	for (const name of Object.keys(pageImporters) as (keyof typeof pageImporters)[]) {
		const original = pageImporters[name];
		const spy = vi.spyOn(pageImporters, name);
		spy.mockImplementation((async () => {
			order.push(name);
			return await original();
		}) as () => Promise<never>);
		onTestFinished(() => {
			spy.mockRestore();
		});
	}
	localStorage.setItem("loco:active-org:v1", "org-acme-12345678");
	localStorage.setItem("loco:active-workspace:v1", "wks-shared");
	await page.viewport(1280, 900);
	history.replaceState(null, "", `${base}?env=production`);
	await renderApp(
		<AuthProvider>
			<ThemeProvider>
				<AppRoutes />
			</ThemeProvider>
		</AuthProvider>,
		{ api: shellApi(), route: `${base}?env=production`, path: "*" },
	);
	await expect.element(sidebar().getByRole("link", { name: "Resources", exact: true })).toBeVisible();
	await expect.poll(() => document.querySelector('[data-slot="page-loader"]')).toBeNull();
	expect(order).toEqual([]);
	await expect.poll(() => order, { timeout: 20_000 }).toContain("Webhooks");
	expect(order[0]).toBe("Resources");
});
