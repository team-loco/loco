import { Code, ConnectError } from "@connectrpc/connect";
import { EnvironmentKind, EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { ResourceOrder, ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { beforeAll, expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { showTitlesAsTooltips } from "@/lib/title-tooltip";
import { AppRoutes } from "@/App";
import { AuthProvider } from "@/auth/AuthProvider";
import { ThemeProvider } from "@/lib/ThemeProvider";
import { renderApp } from "../fixture";
import { base, orgId, shellApi, workspaceId } from "./controls-fixture";
import { renderShell } from "./controls-fixture";

beforeAll(showTitlesAsTooltips);

test("resources: name sorting sends descending order and restores it from the URL", async () => {
	const api = shellApi();
	let result = await renderShell(`${base}/resources?env=production`, api);
	const table = page.getByRole("table", { name: "Services", exact: true });
	const name = table.getByRole("button", { name: "Service", exact: true });
	await expect.element(name).toBeVisible();
	name.element().focus();
	await userEvent.keyboard("{Enter}{Enter}");
	await expect
		.poll(() =>
			api
				.requests(ResourceService, "listWorkspaceResources")
				.findLast((request) => request.orderBy !== ResourceOrder.UNSPECIFIED),
		)
		.toMatchObject({ orderBy: ResourceOrder.NAME, descending: true });
	await expect.poll(() => new URLSearchParams(result.router.state.location.search).get("sort")).toBe("name.desc");
	const address = result.router.state.location;
	await result.unmount();
	result = await renderShell(address.pathname + address.search, shellApi());
	await expect
		.poll(() =>
			result.api
				.requests(ResourceService, "listWorkspaceResources")
				.findLast((request) => request.orderBy !== ResourceOrder.UNSPECIFIED),
		)
		.toMatchObject({ orderBy: ResourceOrder.NAME, descending: true });
	await name.click();
	await expect
		.poll(() =>
			result.api
				.requests(ResourceService, "listWorkspaceResources")
				.findLast((request) => request.orderBy !== ResourceOrder.UNSPECIFIED),
		)
		.toMatchObject({ orderBy: ResourceOrder.NAME, descending: false });
});

test("resources: the Created column sends descending creation order", async () => {
	const result = await renderShell(`${base}/resources?env=production&cols=status,created`, shellApi());
	const table = page.getByRole("table", { name: "Services", exact: true });
	const button = page.getByRole("button", { name: "Created", exact: true });
	button.element().focus();
	await userEvent.keyboard("{Enter}");
	await expect
		.element(table.getByRole("columnheader").filter({ has: button }))
		.toHaveAttribute("aria-sort", "descending");
	await expect
		.poll(() =>
			result.api
				.requests(ResourceService, "listWorkspaceResources")
				.findLast((request) => request.orderBy !== ResourceOrder.UNSPECIFIED),
		)
		.toMatchObject({ orderBy: ResourceOrder.CREATED, descending: true });
	expect(table.element().querySelectorAll("th[aria-sort]")).toHaveLength(1);
});

test("new resources offer service, job, bucket and volume while unavailable types explain Soon", async () => {
	await renderShell(`${base}/resources?env=production`, shellApi());
	await page.getByRole("button", { name: "New resource", exact: true }).click();
	const items = page.getByRole("menu").getByRole("menuitem");
	const labels = [
		"New service",
		"New job",
		"New bucket",
		"New volume",
		/Database\s*Soon/,
		/Cache\s*Soon/,
		/Queue\s*Soon/,
	];
	await expect.element(items).toHaveLength(labels.length);
	for (const [index, label] of labels.entries()) await expect.element(items.nth(index)).toMatchTextContent(label);
	for (const index of [0, 1, 2, 3]) await expect.element(items.nth(index)).not.toHaveAttribute("aria-disabled", "true");
	for (const label of ["Database", "Cache", "Queue"])
		await expect.element(page.getByRole("menuitem", { name: new RegExp(`^${label}`) })).toBeDisabled();
	await expect.element(page.getByRole("menuitem", { name: /Blob/ })).not.toBeInTheDocument();
	await userEvent.keyboard("{Escape}");
});

test("title tooltips follow mouse and focus, dismiss on Escape and explain only clipped text", async () => {
	await renderShell(`${base}/resources?env=production`, shellApi());
	const columns = page.getByRole("button", { name: "Add a column", exact: true });
	const tip = page.getByRole("tooltip");
	await columns.hover();
	await expect.element(tip).toHaveTextContent("Add a column");
	await expect.poll(() => columns.element().getAttribute("title")).toBeFalsy();
	await expect.poll(() => columns.element().getAttribute("aria-describedby")).toMatch(/\bloco-tip\b/);
	await userEvent.keyboard("{Escape}");
	await expect.element(tip).not.toBeInTheDocument();
	await expect.poll(() => columns.element().getAttribute("aria-describedby")).toBeFalsy();
	await userEvent.pointer({ coords: { x: 0, y: 0 } });
	columns.element().focus();
	await expect.element(tip).toHaveTextContent("Add a column");
	await expect.element(columns).toHaveAttribute("title", "Add a column");
	columns.element().blur();
	await expect.element(tip).not.toBeInTheDocument();
	const fits = document.createElement("span");
	fits.title = fits.textContent = "Fits as it is";
	const cut = document.createElement("span");
	cut.style.cssText = "display:block;width:40px;overflow:hidden;white-space:nowrap;text-overflow:ellipsis";
	cut.textContent = "Cut short by its width";
	document.querySelector("main")!.prepend(fits, cut);
	onTestFinished(() => {
		fits.remove();
		cut.remove();
	});
	vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
	try {
		await page.elementLocator(fits).hover();
		await vi.advanceTimersByTimeAsync(700);
		await expect.element(tip).not.toBeInTheDocument();
		await page.elementLocator(cut).hover();
		await vi.advanceTimersByTimeAsync(700);
		await expect.element(tip).toHaveTextContent("Cut short by its width");
	} finally {
		vi.useRealTimers();
	}
});

test("a failed environment list is asked for once, and again on the next page", async () => {
	let down = true;
	const api = shellApi().on(EnvironmentService, {
		listEnvironments: () => {
			if (down) throw new ConnectError("environments unavailable", Code.Internal);
			return { environments: [{ id: "env-1", workspaceId: "wks-1", slug: "production", name: "production" }] };
		},
	});
	await page.viewport(1280, 900);
	localStorage.setItem("loco:active-org:v1", orgId);
	localStorage.setItem("loco:active-workspace:v1", workspaceId);
	const { router } = await renderApp(
		<AuthProvider>
			<ThemeProvider>
				<AppRoutes />
			</ThemeProvider>
		</AuthProvider>,
		{ api, route: `${base}/resources`, path: "*" },
	);
	await expect.element(page.getByRole("alert")).toMatchTextContent(/environments/);
	// A page that loops asks again well within this wait.
	await new Promise((resolve) => setTimeout(resolve, 500));
	expect(api.requests(EnvironmentService, "listEnvironments")).toHaveLength(1);
	down = false;
	await router.navigate(`${base}/secrets`);
	// The address changes once the page's code has downloaded, which can outlast the default wait.
	await expect.element(page.getByRole("heading", { level: 1, name: "Secrets" }), { timeout: 10_000 }).toBeVisible();
	await expect.poll(() => api.requests(EnvironmentService, "listEnvironments")).toHaveLength(2);
	expect(router.state.location.pathname).toBe(`${base}/secrets`);
});

test("a link to an environment the workspace does not have says so and lists the others", async () => {
	const api = shellApi().on(EnvironmentService, {
		listEnvironments: () => ({
			environments: [
				{ id: "env-1", workspaceId: "wks-1", slug: "production", name: "production" },
				{ id: "env-2", workspaceId: "wks-1", slug: "staging", name: "staging" },
				{ id: "env-3", workspaceId: "wks-1", slug: "pr-9", name: "pr-9", kind: EnvironmentKind.PREVIEW },
			],
		}),
	});
	await page.viewport(1280, 900);
	const { router } = await renderApp(
		<AuthProvider>
			<ThemeProvider>
				<AppRoutes />
			</ThemeProvider>
		</AuthProvider>,
		{ api, route: `${base}/secrets?env=deleted`, path: "*" },
	);
	await expect.element(page.getByRole("heading", { name: "Environment not found", exact: true })).toBeVisible();
	await new Promise((resolve) => setTimeout(resolve, 300));
	expect(api.requests(EnvironmentService, "listEnvironments")).toHaveLength(2);
	await expect.element(page.getByRole("button", { name: "pr-9", exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByRole("main")).toMatchTextContent("no environment named deleted");
	expect(router.state.location.search).toBe("?env=deleted");
	await page.getByRole("button", { name: "staging", exact: true }).click();
	await expect.element(page.getByRole("heading", { level: 1, name: "Secrets" })).toBeVisible();
	expect(router.state.location.search).toBe("?env=staging");
	await expect.element(page.getByTitle("Switch environment", { exact: true })).toMatchTextContent("staging");
	expect(localStorage.getItem(`loco:env:v1:${workspaceId}`)).toBe("staging");

	await router.navigate(`${base}/settings?env=deleted`);
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("env")).toBe("production");
});

test("a link to an environment newer than the loaded list reads the list again and opens it", async () => {
	const environments = [{ id: "env-1", workspaceId: "wks-1", slug: "production", name: "production" }];
	let down = false;
	const api = shellApi().on(EnvironmentService, {
		listEnvironments: () => {
			if (down) throw new ConnectError("environments unavailable", Code.Internal);
			return { environments };
		},
	});
	await page.viewport(1280, 900);
	const { router } = await renderApp(
		<AuthProvider>
			<ThemeProvider>
				<AppRoutes />
			</ThemeProvider>
		</AuthProvider>,
		{ api, route: `${base}/resources?env=production`, path: "*" },
	);
	const switcher = page.getByTitle("Switch environment", { exact: true });
	await expect.element(switcher).toMatchTextContent("production");
	environments.push({ id: "env-9", workspaceId: "wks-1", slug: "pr-9", name: "pr-9" });
	await router.navigate(`${base}/resources?env=pr-9`);
	await expect.element(switcher).toMatchTextContent("pr-9");
	expect(router.state.location.search).toBe("?env=pr-9");

	environments.push({ id: "env-10", workspaceId: "wks-1", slug: "pr-10", name: "pr-10" });
	down = true;
	await router.navigate(`${base}/resources?env=pr-10`);
	await expect.element(page.getByRole("alert")).toMatchTextContent(/environments/);
	await expect.element(page.getByRole("heading", { name: "Environment not found" })).not.toBeInTheDocument();
	down = false;
	await page.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(switcher).toMatchTextContent("pr-10");
});
