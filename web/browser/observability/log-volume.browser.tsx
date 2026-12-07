import { LogBucketGroup, ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { beforeAll, expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { showTitlesAsTooltips } from "@/lib/title-tooltip";
import { controlsApi, renderControls } from "./controls-fixture";

// The app installs this once per document; this file's browser document has the same lifetime.
beforeAll(showTitlesAsTooltips);

test("volume totals, loading, hover, mouse and keyboard selection use the same time bucket", async () => {
	const end = Date.now();
	const api = controlsApi();
	const held = api.hold<{ buckets: [] }>();
	api.on(ObservabilityService, { queryLogBuckets: async () => await held.response });
	const result = await renderControls(api, `&view=logs&from=${end - 3_600_000}&to=${end}`);
	const info = () => page.getByRole("group", { name: "Log levels" }).getByRole("button", { name: /^Info/ });
	await expect.element(page.getByText("Request completed (1)", { exact: true })).toBeVisible();
	await expect.element(info()).toMatchTextContent("—");
	await expect.poll(() => api.requests(ObservabilityService, "queryLogBuckets").length).toBeGreaterThan(0);
	held.release({ buckets: [] });
	await expect.element(page.getByRole("slider", { name: /^Log volume/ })).toBeVisible();
	await result.unmount();
	const loaded = await renderControls(controlsApi(), `&view=logs&from=${end - 3_600_000}&to=${end}`);
	const slider = () => page.getByRole("slider", { name: /^Log volume/ });
	await expect.element(info()).toMatchTextContent("10,005");
	await expect.element(slider()).toBeVisible();
	const area = () => page.elementLocator(document.querySelector('[data-slot="volume-bars"]')!);
	const width = Math.ceil(3600 / 59) * 1000;
	const count = Math.floor(end / width) - Math.floor((end - 3_600_000) / width) + 1;
	expect(area().element().firstElementChild!.children).toHaveLength(count);
	const box = area().element().getBoundingClientRect();
	const target = count - 5;
	const point = { x: (box.width * (target + 0.5)) / count, y: box.height / 2 };
	await area().hover({ position: point });
	await expect.element(page.getByRole("tooltip")).toMatchTextContent("lines");
	expect(loaded.api.requests(ObservabilityService, "queryLogBuckets").at(-1)?.params?.groupBy).toBe(
		LogBucketGroup.LEVEL,
	);
	await area().click({ position: point });
	await expect
		.poll(() => new URLSearchParams(loaded.router.state.location.search).get("from"))
		.not.toBe(String(end - 3_600_000));
	const clicked = new URLSearchParams(loaded.router.state.location.search).get("from");
	await userEvent.pointer({ coords: { x: 0, y: 0 } });
	await loaded.router.navigate(`${loaded.router.state.location.pathname}?view=logs&from=${end - 3_600_000}&to=${end}`);
	await expect.element(info()).toMatchTextContent("10,005");
	await expect.element(slider()).toHaveAttribute("max", String(count - 1));
	slider().element().focus();
	await userEvent.keyboard("{ArrowRight}");
	await expect.element(slider()).toHaveAttribute("aria-valuenow", "0");
	await userEvent.keyboard("{End}");
	await expect.element(slider()).toHaveAttribute("aria-valuenow", String(count - 1));
	await expect.element(slider()).toHaveAttribute("max", String(count - 1));
	await userEvent.keyboard("{Home}" + "{ArrowRight}".repeat(target));
	await expect.element(slider()).toHaveAttribute("aria-valuenow", String(target));
	await userEvent.keyboard("{Enter}");
	await expect.poll(() => new URLSearchParams(loaded.router.state.location.search).get("from")).toBe(clicked);
});
