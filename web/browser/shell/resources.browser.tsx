import { ResourceOrder, ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { beforeAll, expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { showTitlesAsTooltips } from "@/lib/title-tooltip";
import { base, shellApi } from "./controls-fixture";
import { renderShell } from "./controls-fixture";

beforeAll(showTitlesAsTooltips);

test("resources: name sorting sends descending order and restores it from the URL", async () => {
	const api = shellApi();
	let result = await renderShell(`${base}/resources?env=production`, api);
	const table = page.getByRole("table", { name: "Resources", exact: true });
	const name = table.getByRole("button", { name: "Resource", exact: true });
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

test("dashboard: name sorting sends descending order", async () => {
	const api = shellApi();
	await renderShell(`${base}?env=production`, api);
	const name = page
		.getByRole("table", { name: "Resources", exact: true })
		.getByRole("button", { name: "Resource", exact: true });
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
});

test("resources: configured size sorting replaces the active sort", async () => {
	const result = await renderShell(`${base}/resources?env=production`, shellApi());
	const table = page.getByRole("table", { name: "Resources", exact: true });
	const size = page.getByRole("button", { name: "Configured size", exact: true });
	await expect.element(size).toBeVisible();
	size.element().focus();
	await userEvent.keyboard("{Enter}");
	await expect
		.element(table.getByRole("columnheader").filter({ has: size }))
		.toHaveAttribute("aria-sort", "descending");
	await expect
		.poll(() =>
			result.api
				.requests(ResourceService, "listWorkspaceResources")
				.findLast((request) => request.orderBy !== ResourceOrder.UNSPECIFIED),
		)
		.toMatchObject({ orderBy: ResourceOrder.SIZE, descending: true });
	expect(table.element().querySelectorAll("th[aria-sort]")).toHaveLength(1);
});

test("resources: an added Created column sends descending creation order", async () => {
	const result = await renderShell(`${base}/resources?env=production`, shellApi());
	const table = page.getByRole("table", { name: "Resources", exact: true });
	await table.getByRole("button", { name: "Add a column", exact: true }).click();
	const created = page.getByRole("menuitemcheckbox", { name: "Created", exact: true });
	await created.click();
	await expect.element(created).toHaveAttribute("aria-checked", "true");
	await userEvent.keyboard("{Escape}");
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

test("new resources offer service and cron while unavailable types explain Soon", async () => {
	await renderShell(`${base}/resources?env=production`, shellApi());
	await page.getByRole("button", { name: "New resource", exact: true }).click();
	const items = page.getByRole("menu").getByRole("menuitem");
	const labels = [
		"New service",
		"New cron job",
		/Database\s*Soon/,
		/Cache\s*Soon/,
		/Queue\s*Soon/,
		/Blob storage\s*Soon/,
		/Function\s*Soon/,
	];
	await expect.element(items).toHaveLength(labels.length);
	for (const [index, label] of labels.entries()) await expect.element(items.nth(index)).toMatchTextContent(label);
	await expect.element(items.nth(0)).not.toHaveAttribute("aria-disabled", "true");
	await expect.element(items.nth(1)).not.toHaveAttribute("aria-disabled", "true");
	for (const label of ["Database", "Cache", "Queue", "Blob storage", "Function"])
		await expect.element(page.getByRole("menuitem", { name: new RegExp(`^${label}`) })).toBeDisabled();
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
