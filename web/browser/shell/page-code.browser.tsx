import { afterEach, beforeEach, describe, expect, onTestFinished, test, vi } from "vitest";
import { QueryClient } from "@tanstack/react-query";
import { page, userEvent } from "vitest/browser";

import { loadPage, pageForAddress, pageImporters, preloadPageSoon } from "@/lib/lazy-pages";
import { reload } from "@/lib/reload";

import { AppRoutes } from "@/App";
import { AuthProvider } from "@/auth/AuthProvider";
import { ThemeProvider } from "@/lib/ThemeProvider";

import { renderApp } from "../fixture";
import { base, renderShell, shellApi } from "./controls-fixture";

type PageName = keyof typeof pageImporters;
const pageNames = Object.keys(pageImporters) as PageName[];

function reportConnection(connection: object) {
	Object.defineProperty(navigator, "connection", { value: connection, configurable: true });
	onTestFinished(() => {
		Object.defineProperty(navigator, "connection", { value: { saveData: true }, configurable: true });
	});
}

// The setup file reports a data-saving connection; tests of page downloads report an ordinary one.
function ordinaryConnection() {
	reportConnection({ saveData: false });
}

function spyOnImporters() {
	const spies = pageNames.map((name) => {
		const spy = vi.spyOn(pageImporters, name);
		onTestFinished(() => {
			spy.mockRestore();
		});
		return [name, spy] as const;
	});
	return (name: string) => spies.find(([spied]) => spied === name)![1];
}

// Replaces a page's download with one that waits for `release`.
function holdImporter(name: PageName) {
	const real = pageImporters[name];
	let release = () => {};
	const gate = new Promise<void>((resolve) => {
		release = resolve;
	});
	const spy = vi.spyOn(pageImporters, name).mockImplementation((async () => {
		await gate;
		return await real();
	}) as never);
	onTestFinished(() => {
		release();
		spy.mockRestore();
	});
	return release;
}

const sidebar = () => page.elementLocator(document.querySelector('[data-slot="sidebar-content"]')!);
const link = (name: string) => sidebar().getByRole("link", { name, exact: true });
const loader = () => document.querySelector('[data-slot="page-loader"]');

async function renderRoutes() {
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
	await expect.element(link("Resources")).toBeVisible();
	await expect.poll(loader).toBeNull();
}

async function freshLazyPages() {
	vi.resetModules();
	return await import("@/lib/lazy-pages");
}

test("a data-saving or 2g connection downloads no page in the background or on aim", async () => {
	const lazy = await freshLazyPages();
	const spies = (Object.keys(lazy.pageImporters) as PageName[]).map((name) => {
		const spy = vi.spyOn(lazy.pageImporters, name);
		onTestFinished(() => {
			spy.mockRestore();
		});
		return spy;
	});
	for (const connection of [{ saveData: true }, { effectiveType: "2g" }, { effectiveType: "slow-2g" }]) {
		reportConnection(connection);
		await lazy.preloadRemainingPages(new AbortController().signal, new QueryClient());
		lazy.preloadPage(`${base}/webhooks`);
	}
	for (const spy of spies) expect(spy).not.toHaveBeenCalled();
});

test("the other pages download once no request is in flight, sidebar pages first, each once", async () => {
	const lazy = await freshLazyPages();
	ordinaryConnection();
	vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
	onTestFinished(() => {
		vi.useRealTimers();
	});
	vi.spyOn(window, "requestIdleCallback").mockImplementation((callback) => {
		queueMicrotask(() => {
			callback({ didTimeout: false, timeRemaining: () => 50 });
		});
		return 0;
	});
	const calls: string[] = [];
	for (const name of pageNames) {
		vi.spyOn(lazy.pageImporters, name).mockImplementation(async () => {
			calls.push(name);
			if (name === "Webhooks" && calls.filter((called) => called === name).length === 1) throw new Error("failed once");
			return (await Promise.resolve({})) as never;
		});
	}
	onTestFinished(() => {
		vi.restoreAllMocks();
	});
	// The opened page is already downloaded.
	await lazy.loadPage("Dashboard");
	const queryClient = new QueryClient();
	let fetching = 1;
	vi.spyOn(queryClient, "isFetching").mockImplementation(() => fetching);
	const run = lazy.preloadRemainingPages(new AbortController().signal, queryClient);
	await vi.advanceTimersByTimeAsync(10_000);
	expect(calls).toEqual(["Dashboard"]);
	fetching = 0;
	await vi.advanceTimersByTimeAsync(1000);
	await run;
	const downloaded = [...new Set(calls)];
	expect(downloaded.slice(0, 2)).toEqual(["Dashboard", "Resources"]);
	expect(new Set(downloaded)).toEqual(new Set(pageNames));
	expect(calls.filter((name) => name === "Dashboard")).toHaveLength(1);
	expect(calls.filter((name) => name === "Webhooks")).toHaveLength(2);
});

test("resting on a link downloads its page, and sweeping across links downloads nothing", async () => {
	ordinaryConnection();
	vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
	onTestFinished(() => {
		vi.useRealTimers();
	});
	const importer = spyOnImporters();
	preloadPageSoon(`${base}/webhooks`);
	await vi.advanceTimersByTimeAsync(50);
	preloadPageSoon(`${base}/team`);
	await vi.advanceTimersByTimeAsync(50);
	expect(importer("Webhooks")).not.toHaveBeenCalled();
	await vi.advanceTimersByTimeAsync(100);
	expect(importer("Team")).not.toHaveBeenCalled();
	preloadPageSoon("/org/org-1/team");
	await vi.advanceTimersByTimeAsync(100);
	expect(importer("Team")).toHaveBeenCalledOnce();
});

test("opening the shell downloads no page's code, and a sidebar link's page downloads when the pointer rests on it", async () => {
	ordinaryConnection();
	const importer = spyOnImporters();
	await renderShell();
	const resources = link("Resources");
	await expect.element(resources).toBeVisible();
	expect(importer("Resources")).not.toHaveBeenCalled();
	expect(importer("Settings")).not.toHaveBeenCalled();

	await userEvent.hover(resources);
	await expect.poll(() => importer("Resources").mock.calls.length).toBeGreaterThan(0);
	expect(importer("Settings")).not.toHaveBeenCalled();
});

test("keyboard focus on a sidebar link downloads that page's code", async () => {
	ordinaryConnection();
	const importer = spyOnImporters();
	await renderShell();
	const resources = link("Resources");
	await expect.element(resources).toBeVisible();
	(resources.element() as HTMLElement).focus();
	await expect.poll(() => importer("Resources").mock.calls.length).toBeGreaterThan(0);
});

test("highlighting a page in the command palette downloads that page's code", async () => {
	ordinaryConnection();
	const importer = spyOnImporters();
	await renderShell();
	await page.getByRole("button", { name: "Search and run commands" }).click();
	const input = page.getByRole("combobox", {
		name: "Search resources, pages and actions",
	});
	await userEvent.type(input, "Tokens");
	await expect.poll(() => importer("Tokens").mock.calls.length).toBeGreaterThan(0);
});

test("a click on a page whose code is still downloading shows the placeholder over the old page, then the new page", async () => {
	const release = holdImporter("Resources");
	await renderRoutes();
	const dashboard = page.getByRole("heading", { name: "Dashboard", exact: true }).element();
	// A bare click, with no pointer movement before it, as a tap or a shortcut gives.
	(link("Resources").element() as HTMLElement).click();
	await expect.poll(loader).not.toBeNull();
	expect(dashboard.isConnected).toBe(true);
	release();
	await expect.element(page.getByRole("table", { name: "Services", exact: true })).toBeVisible();
	expect(loader()).toBeNull();
	expect(dashboard.isConnected).toBe(false);
});

test("going back to a page during a slow download shows that page and no placeholder", async () => {
	holdImporter("Audit");
	await renderRoutes();
	const dashboard = page.getByRole("heading", { name: "Dashboard", exact: true }).element();
	(link("Audit log").element() as HTMLElement).click();
	await expect.poll(loader).not.toBeNull();
	(link("Dashboard").element() as HTMLElement).click();
	await expect.poll(loader).toBeNull();
	await expect.element(page.getByRole("heading", { name: "Dashboard", exact: true })).toBeVisible();
	expect(page.getByRole("heading", { name: "Dashboard", exact: true }).element()).toBe(dashboard);
});

test("an address maps to the page that renders it, the system audit log to Audit and the rest of the system area to System", () => {
	expect(pageForAddress("/org/o/wks/w/resource/r?env=production#logs")).toBe("Resource");
	expect(pageForAddress("/org/o/wks/w")).toBe("Dashboard");
	expect(pageForAddress("/org/o/settings")).toBe("Settings");
	expect(pageForAddress("/system/audit")).toBe("Audit");
	expect(pageForAddress("/system/clusters/c1")).toBe("System");
	expect(pageForAddress("/nowhere")).toBeNull();
});

vi.mock("@/lib/reload", () => ({ reload: vi.fn() }));

describe("a page whose code fails to download", () => {
	let meta: HTMLMetaElement;
	const serve = (version: string | null) =>
		vi
			.spyOn(window, "fetch")
			.mockImplementation(
				async () => await Promise.resolve(version === null ? Response.error() : Response.json({ version })),
			);

	beforeEach(() => {
		sessionStorage.clear();
		meta = document.createElement("meta");
		meta.name = "loco-version";
		meta.content = "build-1";
		document.head.append(meta);
		vi.mocked(reload).mockClear();
		vi.spyOn(pageImporters, "Resources").mockRejectedValue(new Error("chunk is gone"));
	});
	afterEach(() => {
		meta.remove();
		sessionStorage.clear();
		vi.useRealTimers();
		vi.restoreAllMocks();
	});

	test("shows the error when the same build is served", async () => {
		serve("build-1");
		await expect(loadPage("Resources")).rejects.toThrow("chunk is gone");
		expect(reload).not.toHaveBeenCalled();
	});

	test("shows the error when the served build cannot be read", async () => {
		serve(null);
		await expect(loadPage("Resources")).rejects.toThrow("chunk is gone");
		expect(reload).not.toHaveBeenCalled();
	});

	test("shows the error when the tab reloaded a moment ago", async () => {
		serve("build-2");
		sessionStorage.setItem("loco:page-code-reload:v1", String(Date.now() - 1000));
		await expect(loadPage("Resources")).rejects.toThrow("chunk is gone");
		expect(reload).not.toHaveBeenCalled();
	});

	test("shows the error when the browser blocks storage", async () => {
		serve("build-2");
		vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
			throw new DOMException("blocked", "SecurityError");
		});
		await expect(loadPage("Resources")).rejects.toThrow("chunk is gone");
		expect(reload).not.toHaveBeenCalled();
	});

	test("reloads once for a newer build, however many downloads fail, then shows the error if the reload never starts", async () => {
		vi.useFakeTimers({ toFake: ["setTimeout"] });
		serve("build-2");
		const settled = vi.fn();
		const first = loadPage("Resources").then(settled, settled);
		const second = loadPage("Resources").then(settled, settled);
		await vi.waitFor(() => {
			expect(reload).toHaveBeenCalledTimes(1);
		});
		expect(settled).not.toHaveBeenCalled();
		await vi.advanceTimersByTimeAsync(3000);
		await Promise.all([first, second]);
		expect(settled).toHaveBeenCalledTimes(2);
		expect(reload).toHaveBeenCalledTimes(1);

		await vi.advanceTimersByTimeAsync(0);
		const third = loadPage("Resources").then(settled, settled);
		await vi.waitFor(() => {
			expect(reload).toHaveBeenCalledTimes(2);
		});
		await vi.advanceTimersByTimeAsync(3000);
		await third;
	});
});
