import { LogBucketGroup, ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { controlsApi, entries, renderControls } from "./controls-fixture";

const search = () => page.getByRole("combobox", { name: "Search and filter" });

test("only an applied search can be pinned", async () => {
	const result = await renderControls(controlsApi(), "&view=logs&live=0&q=checkout");
	await expect.element(page.getByRole("button", { name: "Pin this search" })).toBeVisible();
	await expect.element(search()).toHaveValue("checkout");
	await result.router.navigate(`${result.router.state.location.pathname}?view=logs&live=0`);
	await search().fill("checkout lev");
	await expect.element(page.getByRole("option", { name: /^level/ })).toBeVisible();
	await expect.element(page.getByRole("button", { name: "Clear", exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByRole("button", { name: "Pin this search" })).not.toBeInTheDocument();
	await userEvent.keyboard("{Escape}");
});

test("Enter closes suggestions, clears empty editing input and applies text without losing a level filter", async () => {
	const { router } = await renderControls(controlsApi(), "&view=logs&live=0&q=level:warn");
	await search().click();
	const suggestions = page.getByRole("listbox", { name: "Suggestions" });
	await expect.element(suggestions).toBeVisible();
	await userEvent.keyboard("{Enter}");
	await expect.element(suggestions).not.toBeInTheDocument();
	await expect.element(search()).toHaveValue("");
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("q")).toBe("level:warn");
	await userEvent.keyboard("checkout ");
	await expect.element(suggestions).toBeVisible();
	await userEvent.keyboard("{Enter}");
	await expect.element(suggestions).not.toBeInTheDocument();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("q")).toBe("level:warn checkout");
});

test("suggestions lazily load resource counts, explain exclusions, select with keys and show no matches", async () => {
	const api = controlsApi();
	await renderControls(api);
	await expect.element(search()).toBeVisible();
	await expect
		.poll(() =>
			api.requests(ObservabilityService, "queryLogBuckets").some((req) => req.params!.groupBy === LogBucketGroup.LEVEL),
		)
		.toBe(true);
	expect(
		api
			.requests(ObservabilityService, "queryLogBuckets")
			.filter((req) => req.params!.groupBy === LogBucketGroup.RESOURCE),
	).toHaveLength(0);
	await search().fill("-lev");
	await expect.element(page.getByRole("option", { name: /^-level/ })).toBeVisible();
	await search().fill("lev");
	await expect.element(page.getByRole("option", { name: /^Search messages for “lev”/ })).toBeVisible();
	await expect.element(search()).toHaveAttribute("aria-expanded", "true");
	const popup = () => page.elementLocator(document.querySelector('[data-slot="combobox-content"]')!);
	await expect.element(popup()).toMatchTextContent("exclude");
	await expect.element(popup()).toMatchTextContent("@user.id:42 JSON field");
	await expect.element(popup()).not.toMatchTextContent("either");
	await page.getByRole("option", { name: /^level/ }).click();
	await expect.element(search()).toHaveValue("level:");
	await search().fill("level:warn");
	await userEvent.keyboard("{Tab}");
	await expect.element(search()).toHaveValue("");
	await search().fill("resource:");
	await expect.element(page.getByRole("option", { name: /^resource:controls-pilot/ })).toMatchTextContent("647");
	await expect.element(page.getByRole("option", { name: /^resource:controls-alpha/ })).toBeVisible();
	await expect.element(page.getByText("resource values", { exact: true })).toBeVisible();
	await search().fill("region:us");
	await expect.element(page.getByText("region values, counts from loaded lines")).toBeVisible();
	await userEvent.keyboard("{Escape}");
	await expect.element(search()).toHaveAttribute("aria-expanded", "false");
});

for (const view of ["logs", "traces"])
	test(`slash focuses ${view} search and allows immediate typing`, async () => {
		await renderControls(controlsApi(), `&view=${view}&live=0`);
		await expect.element(search()).toBeVisible();
		if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
		await userEvent.keyboard("/checkout");
		await expect.element(search()).toHaveFocus();
		await expect.element(search()).toHaveValue("checkout");
		await userEvent.keyboard("/");
		await expect.element(search()).toHaveValue("checkout/");
	});

for (const view of ["logs", "traces"])
	test(`minus suggests exclusion fields in ${view}`, async () => {
		const { router } = await renderControls(controlsApi(), `&view=${view}&live=0`);
		await search().fill("-");
		await expect.element(page.getByRole("option", { name: /^-resource/ })).toBeVisible();
		await page.getByRole("option", { name: /^-resource/ }).click();
		await expect.element(search()).toHaveValue("-resource:");
		await search().fill("-resource:controls-pilot");
		await userEvent.keyboard("{Tab}");
		await expect
			.poll(() => new URLSearchParams(router.state.location.search).get("q"))
			.toBe("-resource:controls-pilot");
	});

test("wrapped filters keep Clear beside the first row and fit a phone viewport", async () => {
	await renderControls(
		controlsApi(),
		"&view=traces&live=0&q=" +
			encodeURIComponent(
				'status:error -resource:controls-pilot -context.cause:"HTTP request ended: context canceled" -service.name:worker',
			),
	);
	await page.viewport(390, 900);
	await expect.element(search()).toBeVisible();
	const first = document.querySelector('[data-slot="query-token"]')!.getBoundingClientRect();
	const clear = page.getByRole("button", { name: "Clear", exact: true }).element().getBoundingClientRect();
	expect(clear.top).toBeLessThan(first.bottom);
	expect(document.documentElement.scrollWidth).toBeLessThanOrEqual(window.innerWidth);
	await page.getByRole("button", { name: "Clear", exact: true }).click();
	await expect.element(page.getByRole("button", { name: /^Remove context.cause/ })).not.toBeInTheDocument();
});

test("a long chip value truncates with the full value as its title and does not scroll the page", async () => {
	const value = "x".repeat(300);
	await renderControls(controlsApi(), `&view=logs&live=0&q=${encodeURIComponent(`resource:${value}`)}`);
	await page.viewport(390, 900);
	await expect.element(search()).toBeVisible();
	const chip = document.querySelector('[data-slot="query-token"]')!;
	expect(chip.querySelector(`[title="${value}"]`)).not.toBeNull();
	expect(chip.getBoundingClientRect().right).toBeLessThanOrEqual(window.innerWidth);
	expect(document.documentElement.scrollWidth).toBeLessThanOrEqual(window.innerWidth);
});

test("on a single-line bar Clear is vertically centred on the input", async () => {
	await renderControls(controlsApi(), "&view=logs&live=0&q=level%3Awarn");
	await expect.element(search()).toBeVisible();
	const centre = (r: DOMRect) => r.top + r.height / 2;
	const clear = page.getByRole("button", { name: "Clear", exact: true }).element().getBoundingClientRect();
	expect(Math.abs(centre(clear) - centre(search().element().getBoundingClientRect()))).toBeLessThanOrEqual(1);
});

test("minus then Enter picks the first exclusion key, and Escape then Enter searches for the text", async () => {
	const { router } = await renderControls(controlsApi(), "&view=logs&live=0");
	await search().fill("-");
	await expect.element(page.getByRole("option", { name: /^-resource/ })).toBeVisible();
	await userEvent.keyboard("{Enter}");
	await expect.element(search()).toHaveValue("-resource:");
	await search().fill("-");
	await userEvent.keyboard("{Escape}{Enter}");
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("q")).toBe("-");
});

test("a field-shaped word inside a quoted phrase stays part of the phrase", async () => {
	const { router } = await renderControls(controlsApi(), "&view=logs&live=0");
	await search().fill('"invalid level:error ');
	await expect.element(search()).toHaveValue('"invalid level:error ');
	expect(document.querySelector('[data-slot="query-token"]')).toBeNull();
	await search().fill('"invalid level:error received"');
	await userEvent.keyboard("{Escape}{Enter}");
	await expect
		.poll(() => new URLSearchParams(router.state.location.search).get("q"))
		.toBe('"invalid level:error received"');
	expect(document.querySelector('[data-slot="query-token"]')).toBeNull();
});

test("the logs filter box suggests the attributes of the loaded lines", async () => {
	await renderControls(controlsApi(), "&view=logs&live=0");
	await search().click();
	await expect.element(page.getByRole("option", { name: /^cloud\.region/ })).toBeVisible();
	await search().fill("clo");
	await expect.element(page.getByRole("option", { name: /^cloud\.region/ })).toBeVisible();
	await search().fill("zzz");
	await expect.element(page.getByRole("option", { name: /^cloud\.region/ })).not.toBeInTheDocument();
});

test("the logs filter box offers attributes negated and lists an attribute named like a field once", async () => {
	const api = controlsApi();
	api.on(ObservabilityService, {
		queryLogs: () => ({
			entries: entries.map((entry) => ({ ...entry, logAttributes: { method: "GET", "http.route": "/cart" } })),
		}),
	});
	await renderControls(api, "&view=logs&live=0");
	await search().fill("-");
	await expect.element(page.getByRole("option", { name: /^-cloud\.region/ })).toBeVisible();
	await expect.element(page.getByRole("option", { name: /^-http\.route/ })).toBeVisible();
	await expect.element(page.getByRole("option", { name: /^-method/ })).toBeVisible();
	await search().fill("");
	await expect.element(page.getByRole("option", { name: /^method/ })).toBeVisible();
	await search().fill("HTTP.R");
	await expect.element(page.getByRole("option", { name: /^http\.route/ })).toBeVisible();
});

test("a duration comparison picked from the attribute list stays a comparison", async () => {
	const { router } = await renderControls(controlsApi(), "&view=traces&live=0");
	const query = () => new URLSearchParams(router.state.location.search).get("q");
	await search().click();
	await page.getByRole("option", { name: /^duration/ }).click();
	await expect.element(search()).toHaveValue("duration:");
	await userEvent.keyboard(">100{Enter}");
	await expect.poll(query).toBe("duration:>100");
	await expect.element(page.getByText("duration compares milliseconds")).not.toBeInTheDocument();
	await search().fill("duration:");
	await page.getByRole("option", { name: /^duration:>500/ }).click();
	await expect.poll(query).toBe("duration:>100 duration:>500");
});

test("a typed wildcard stays a prefix match", async () => {
	const { router } = await renderControls(controlsApi(), "&view=traces&live=0");
	await search().fill("resource:controls-*");
	await userEvent.keyboard("{Tab}");
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("q")).toBe("resource:controls-*");
});

test("a typed group applies on Enter, and picking a value inside one keeps it in the text", async () => {
	const { router } = await renderControls(controlsApi(), "&view=traces&live=0");
	const query = () => new URLSearchParams(router.state.location.search).get("q");
	await search().fill("(resource:controls-pilot OR resource:controls-alpha)");
	await userEvent.keyboard("{Enter}");
	await expect.poll(query).toBe("(resource:controls-pilot OR resource:controls-alpha)");
	await search().fill("resource:controls-pilot OR resource:controls-al");
	await page.getByRole("option", { name: /^resource:controls-alpha/ }).click();
	await expect.element(search()).toHaveValue("resource:controls-pilot OR resource:controls-alpha ");
	await userEvent.keyboard("{Enter}");
	await expect.poll(query).toBe("resource:controls-pilot OR resource:controls-alpha");
});

test("picking a second value of a field matches either value, and typing continues after the group", async () => {
	const { router } = await renderControls(controlsApi(), "&view=traces&live=0&q=resource:controls-pilot");
	const query = () => new URLSearchParams(router.state.location.search).get("q");
	await search().fill("resource:controls-al");
	await page.getByRole("option", { name: /^resource:controls-alpha/ }).click();
	const group = "(resource:controls-pilot OR resource:controls-alpha)";
	await expect.poll(query).toBe(group);
	await expect.element(search()).toHaveValue(`${group} `);
	await userEvent.keyboard("checkout{Escape}{Enter}");
	await expect.poll(query).toBe(`${group} checkout`);
});
