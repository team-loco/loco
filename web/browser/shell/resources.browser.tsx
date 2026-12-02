import { create } from "@bufbuild/protobuf";
import { ResourceEnvironmentSchema } from "@gen/loco/resource/v1/resource_pb";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { ResourceOrder, ResourceService, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { beforeAll, expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { showTitlesAsTooltips } from "@/lib/title-tooltip";
import { base, environmentId, resources, shellApi } from "./controls-api";
import { renderShell } from "./controls-fixture";

beforeAll(showTitlesAsTooltips);

function resourceApi() {
	const sorted = resources
		.toSorted((a, b) => a.name.localeCompare(b.name))
		.map((resource, i) => ({
			...resource,
			type: ResourceType.SERVICE,
			createdAt: timestampFromMs(Date.now() - (3 - i) * 60_000),
			environments: [
				create(ResourceEnvironmentSchema, {
					environmentId,
					spec: {
						spec: {
							case: "service" as const,
							value: {
								regions: {
									"us-ca-1": {
										enabled: true,
										cpu: `${(i + 1) * 100}m`,
										memory: "128Mi",
										minReplicas: 1,
										maxReplicas: 1,
									},
								},
							},
						},
					},
				}),
			],
		}));
	return shellApi().on(ResourceService, {
		listWorkspaceResources: () => ({
			resources: sorted,
			totalCount: sorted.length,
		}),
	});
}

for (const view of ["resources", "dashboard"] as const)
	test(`${view}: name sorting sends descending order and restores it from the URL`, async () => {
		const api = resourceApi();
		let result = await renderShell(
			view === "resources" ? `${base}/resources?env=production` : `${base}?env=production`,
			api,
		);
		const table = page.getByRole("table", { name: "Resources", exact: true });
		const name = table.getByRole("button", { name: "Resource", exact: true });
		await expect.element(name).toBeVisible();
		name.element().focus();
		await userEvent.keyboard("{Enter}{Enter}");
		await expect
			.poll(() => api.requests(ResourceService, "listWorkspaceResources").at(-1))
			.toMatchObject({ orderBy: ResourceOrder.NAME, descending: true });
		if (view === "dashboard") return;
		await expect.poll(() => new URLSearchParams(result.router.state.location.search).get("sort")).toBe("name.desc");
		const address = result.router.state.location;
		await result.unmount();
		result = await renderShell(address.pathname + address.search, resourceApi());
		await expect
			.poll(() => result.api.requests(ResourceService, "listWorkspaceResources").at(-1))
			.toMatchObject({ orderBy: ResourceOrder.NAME, descending: true });
		await name.click();
		await expect
			.poll(() => result.api.requests(ResourceService, "listWorkspaceResources").at(-1))
			.toMatchObject({ orderBy: ResourceOrder.NAME, descending: false });
		for (const [label, order] of [
			["Configured size", ResourceOrder.SIZE],
			["Created", ResourceOrder.CREATED],
		] as const) {
			if (label === "Created") {
				await table.getByRole("button", { name: "Add a column", exact: true }).click();
				const created = page.getByRole("menuitemcheckbox", { name: "Created", exact: true });
				await created.click();
				await expect.element(created).toHaveAttribute("aria-checked", "true");
				await userEvent.keyboard("{Escape}");
			}
			const button = page.getByRole("button", { name: label, exact: true });
			button.element().focus();
			await userEvent.keyboard("{Enter}");
			await expect
				.element(table.getByRole("columnheader").filter({ has: button }))
				.toHaveAttribute("aria-sort", "descending");
			await expect
				.poll(() => result.api.requests(ResourceService, "listWorkspaceResources").at(-1))
				.toMatchObject({ orderBy: order, descending: true });
			expect(table.element().querySelectorAll("th[aria-sort]")).toHaveLength(1);
		}
	});

test("new resources offer service and cron while unavailable types explain Soon", async () => {
	await renderShell(`${base}/resources?env=production`, resourceApi());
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
	await renderShell(`${base}/resources?env=production`, resourceApi());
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
