import { create } from "@bufbuild/protobuf";
import { TraceSpanSchema } from "@gen/loco/observability/v1/observability_pb";
import { expect, test, onTestFinished } from "vitest";
import { page, userEvent } from "vitest/browser";
import { renderTraces, rootName, stamp, traceApi, traceId, drawer, flame, traceRow } from "./trace-fixture";

async function drag(element: Element, dx: number, dy: number) {
	const box = element.getBoundingClientRect();
	const x = box.x + box.width / 2;
	const y = box.y + Math.min(20, box.height / 2);
	await userEvent.pointer([
		{ keys: "[MouseLeft>]", coords: { x, y } },
		{ coords: { x: x + dx, y: y + dy } },
		{ keys: "[/MouseLeft]" },
	]);
}

test("drawer and span details resize with pointer and keyboard, persist, and clamp to the viewport", async () => {
	await page.viewport(1280, 800);
	const { api } = traceApi();
	await renderTraces(api, `&trace=${traceId}`);
	await expect.element(drawer()).toBeVisible();
	const grip = drawer().getByRole("separator", { name: "Resize drawer", exact: true });
	const width = drawer().element().getBoundingClientRect().width;
	// An untouched drawer has no saved width; its handle reports the drawn one, inside the window's bounds.
	await expect.element(grip).toHaveAttribute("aria-valuenow", String(Math.round(width)));
	await expect.element(grip).toHaveAttribute("aria-valuemin", "380");
	await expect.element(grip).toHaveAttribute("aria-valuemax", "1264");
	await drag(grip.element(), 200, 0);
	await expect.poll(() => drawer().element().getBoundingClientRect().width).toBeLessThan(width - 150);
	await grip.dblClick();
	await expect.poll(() => drawer().element().getBoundingClientRect().width).toBeGreaterThan(width - 1);
	const details = drawer().getByRole("separator", { name: "Resize span details", exact: true, includeHidden: true });
	await expect.element(details).toHaveAttribute("aria-valuenow", "400");
	const panelWidth = () => details.element().parentElement!.parentElement!.getBoundingClientRect().width;
	const initial = panelWidth();
	await drag(details.element(), -100, 0);
	await expect.element(details).toHaveAttribute("aria-valuenow", String(initial + 100));
	await expect.poll(() => Math.abs(panelWidth() - initial - 100)).toBeLessThanOrEqual(1);
	details.element().focus();
	await userEvent.keyboard("{ArrowRight}");
	await expect.element(details).toHaveAttribute("aria-valuenow", String(initial + 84));
	await expect.poll(() => Math.abs(panelWidth() - initial - 84)).toBeLessThanOrEqual(1);
	await drawer().getByRole("button", { name: "Close", exact: true }).click();
	await traceRow().click();
	await expect.element(details).toHaveAttribute("aria-valuenow", String(initial + 84));
	await expect.poll(() => Math.abs(panelWidth() - initial - 84)).toBeLessThanOrEqual(1);
	details.element().focus();
	await userEvent.keyboard("{ArrowLeft}".repeat(40));
	expect(panelWidth()).toBeLessThanOrEqual(drawer().element().getBoundingClientRect().width * 0.6);
	await page.viewport(390, 844);
	await expect.element(details).not.toBeVisible();
	await expect.element(drawer().getByRole("button", { name: `Copy trace ID ${traceId}` })).toBeVisible();
});

test("bottom panel drag reports its rendered height, reaches the minimum, and leaves only tabs when collapsed", async () => {
	await page.viewport(1280, 800);
	const { api } = traceApi();
	await renderTraces(api, `&trace=${traceId}`);
	const resize = drawer().getByRole("separator", { name: "Resize bottom panel", exact: true });
	const panel = drawer().getByRole("region", { name: "Trace bottom panel", exact: true });
	await expect.element(resize).toBeVisible();
	await drag(resize.element(), 0, -900);
	const maximum = Number(resize.element().getAttribute("aria-valuenow"));
	expect(Math.abs(panel.element().getBoundingClientRect().height - maximum)).toBeLessThanOrEqual(1);
	await expect.element(resize).toHaveAttribute("aria-valuemax", String(maximum));
	await drag(resize.element(), 0, 100);
	await expect.element(resize).toHaveAttribute("aria-valuenow", String(maximum - 100));
	expect(Math.abs(panel.element().getBoundingClientRect().height - (maximum - 100))).toBeLessThanOrEqual(1);
	await drag(resize.element(), 0, 900);
	await expect.element(resize).toHaveAttribute("aria-valuenow", "192");
	expect(Math.abs(panel.element().getBoundingClientRect().height - 192)).toBeLessThanOrEqual(1);
	await drawer().getByRole("button", { name: "Collapse bottom panel" }).click();
	await expect.element(resize).not.toBeInTheDocument();
	expect(panel.element().getBoundingClientRect().height).toBeLessThan(192);
	await drawer().getByRole("button", { name: "Expand bottom panel" }).click();
	await expect.element(resize).toHaveAttribute("aria-valuenow", "192");
});

test("pointer brushing, wheel zoom, minimap movement and reset work in both trace views", async () => {
	const resizeErrors: string[] = [];
	const onError = (event: ErrorEvent) => {
		if (event.message.includes("ResizeObserver")) {
			resizeErrors.push(event.message);
		}
	};
	window.addEventListener("error", onError);
	onTestFinished(() => {
		window.removeEventListener("error", onError);
	});
	await page.viewport(1280, 800);
	const { api } = traceApi();
	await renderTraces(api, `&trace=${traceId}`);
	const overview = drawer().getByRole("slider", { name: "Trace overview" });
	for (const name of ["Flame graph", "Waterfall"]) {
		await drawer().getByRole("button", { name, exact: true }).click();
		const plot = drawer().getByRole("region", { name });
		const axis = plot.element().querySelector("[data-trace-axis]")!;
		const box = axis.getBoundingClientRect();
		await userEvent.pointer([
			{ keys: "[MouseLeft>]", target: axis, coords: { x: box.width * 0.2, y: 8 } },
			{ target: axis, coords: { x: box.width * 0.6, y: 8 } },
			{ keys: "[/MouseLeft]" },
		]);
		await expect.element(overview).toHaveAttribute("aria-valuetext", "20–60% of trace");
		const mini = overview.element().getBoundingClientRect();
		await userEvent.pointer([
			{ keys: "[MouseLeft>]", target: overview, coords: { x: mini.width * 0.3, y: 12 } },
			{ target: overview, coords: { x: mini.width * 0.4, y: 12 } },
			{ keys: "[/MouseLeft]" },
		]);
		await expect.element(overview).toHaveAttribute("aria-valuetext", "30–70% of trace");
		await overview.click({ position: { x: mini.width * 0.85, y: 12 } });
		await expect.element(overview).toHaveAttribute("aria-valuetext", "60–100% of trace");
		await userEvent.pointer([
			{ keys: "[MouseLeft>]", target: overview, coords: { x: mini.width * 0.1, y: 12 } },
			{ target: overview, coords: { x: mini.width * 0.4, y: 12 } },
			{ keys: "[/MouseLeft]" },
		]);
		await expect.element(overview).toHaveAttribute("aria-valuetext", "10–40% of trace");
		await drawer().getByRole("button", { name: "Reset zoom", exact: true }).click();
		await expect.element(overview).not.toBeInTheDocument();
		if (name === "Flame graph") {
			await plot.getByRole("button", { name: /^frontend-proxy POST/ }).hover();
			await expect.element(page.getByRole("tooltip")).toMatchTextContent(rootName);
		} else await plot.hover({ position: { x: 150, y: 50 } });
		if (name === "Waterfall") await userEvent.keyboard("{Control>}");
		await userEvent.wheel(plot, { delta: { y: -250 } });
		if (name === "Waterfall") await userEvent.keyboard("{/Control}");
		await expect.element(overview).toBeVisible();
		for (const bar of plot.element().querySelectorAll("[aria-describedby]")) {
			expect(document.getElementById(bar.getAttribute("aria-describedby")!)).not.toBeNull();
		}
		const before = overview.element().getAttribute("aria-valuetext");
		await userEvent.wheel(plot, { delta: { x: 200 } });
		await expect.element(overview).not.toHaveAttribute("aria-valuetext", before!);
		await drawer().getByRole("button", { name: "Reset zoom", exact: true }).click();
	}
	await new Promise(requestAnimationFrame);
	await new Promise(requestAnimationFrame);
	expect(resizeErrors).toEqual([]);
});

test("concurrent spans remain individually clickable and resource time is not double counted", async () => {
	await page.viewport(1280, 800);
	const rows = [
		["root", "", "frontend", 0, 10],
		["lookup", "root", "product-catalog", 0.5, 8],
		["a", "lookup", "product-catalog", 1, 2.62],
		["b", "lookup", "product-catalog", 2, 3.98],
		["cache", "a", "cache", 2, 4],
		["c", "lookup", "product-catalog", 4, 3],
	] as const;
	const spans = rows.map(([id, parent, service, offset, duration]) =>
		create(TraceSpanSchema, {
			traceId,
			spanId: id,
			parentSpanId: parent,
			name: id === "root" ? rootName : id,
			serviceName: service,
			startTime: stamp(offset),
			durationNanos: BigInt(duration * 1_000_000),
		}),
	);
	const { api } = traceApi(spans);
	const { router } = await renderTraces(api, `&trace=${traceId}`);
	await expect.element(flame().getByRole("button")).toHaveLength(6);
	await flame()
		.getByRole("button", { name: /^product-catalog lookup,/ })
		.hover();
	await expect.element(page.getByRole("tooltip")).toMatchTextContent("lookup");
	await expect.element(page.getByRole("tooltip")).toMatchTextContent("self ");
	await expect.element(page.getByRole("tooltip")).not.toMatchTextContent("Double-click");
	await userEvent.pointer({ coords: { x: 0, y: 0 } });
	await expect.element(page.getByRole("tooltip")).not.toBeInTheDocument();
	flame()
		.getByRole("button", { name: /^product-catalog lookup,/ })
		.element()
		.focus();
	await expect.element(page.getByRole("tooltip")).toMatchTextContent("lookup");
	expect(document.activeElement?.getAttribute("aria-describedby")).toBe(page.getByRole("tooltip").element().id);
	(document.activeElement as HTMLElement).blur();
	await expect.element(page.getByRole("tooltip")).not.toBeInTheDocument();
	await flame()
		.getByRole("button", { name: /^product-catalog lookup,/ })
		.hover();
	await flame()
		.getByRole("button", { name: /^cache cache,/ })
		.hover();
	await expect.element(page.getByRole("tooltip")).toMatchTextContent("cache");
	await expect.element(page.getByRole("tooltip")).not.toMatchTextContent("lookup");
	const lookup = flame()
		.getByRole("button", { name: /^product-catalog lookup,/ })
		.element()
		.getBoundingClientRect();
	expect(
		document
			.elementsFromPoint(lookup.x + lookup.width / 2, lookup.y + lookup.height / 2)
			.every((element) => !element.hasAttribute("title")),
	).toBe(true);
	for (const span of spans) {
		await page.elementLocator(flame().element().querySelector(`[data-span-id="${span.spanId}"]`)!).click();
		await expect.poll(() => new URLSearchParams(router.state.location.search).get("span")).toBe(span.spanId);
	}
	await userEvent.pointer({ coords: { x: 0, y: 0 } });
	await expect.element(page.getByRole("tooltip")).not.toBeInTheDocument();
	const ranking = drawer().getByRole("group", { name: "Time spent per resource" });
	const text = ranking.element().textContent;
	const percentages = [...text.matchAll(/\((<?)(\d+)%\)/g)].map((match) => Number(match[2]));
	expect(percentages.reduce((sum, n) => sum + n, 0)).toBeLessThanOrEqual(101);
	await drawer().getByRole("button", { name: "Waterfall", exact: true }).click();
	await expect.poll(() => drawer().element().querySelectorAll("[data-span]").length).toBe(6);
});

test("minimap dragging, plot panning and canceling a drag keep the chosen time window", async () => {
	await page.viewport(1280, 800);
	const { api } = traceApi();
	await renderTraces(api, `&trace=${traceId}`);
	await flame()
		.getByRole("button", { name: /^payment POST \/payments\/authorize,/ })
		.dblClick();
	const overview = drawer().getByRole("slider", { name: "Trace overview" });
	await expect.element(overview).toBeVisible();
	const original = overview.element().getAttribute("aria-valuetext");
	await drag(overview.element(), -20, 0);
	await expect.element(overview).not.toHaveAttribute("aria-valuetext", original!);
	await drawer().getByRole("button", { name: "Reset zoom", exact: true }).click();
	await userEvent.keyboard("{Control>}");
	await userEvent.wheel(flame(), { delta: { y: -250 } });
	await userEvent.keyboard("{/Control}");
	await expect.element(overview).toBeVisible();
	const plot = drawer().element().querySelector<HTMLElement>("[data-trace-plot]")!;
	const before = overview.element().getAttribute("aria-valuetext");
	await drag(plot, -60, 0);
	await expect.element(overview).not.toHaveAttribute("aria-valuetext", before!);
	const box = plot.getBoundingClientRect();
	await userEvent.pointer([
		{ keys: "[MouseLeft>]", coords: { x: box.x + 160, y: box.y + 50 } },
		{ coords: { x: box.x + 140, y: box.y + 50 } },
	]);
	plot.dispatchEvent(new PointerEvent("pointercancel", { pointerId: 1, bubbles: true }));
	await new Promise<void>((resolve) => {
		requestAnimationFrame(() => {
			requestAnimationFrame(() => {
				resolve();
			});
		});
	});
	const canceled = overview.element().getAttribute("aria-valuetext");
	await userEvent.pointer([{ coords: { x: box.x + 100, y: box.y + 50 } }, { keys: "[/MouseLeft]" }]);
	expect(overview.element().getAttribute("aria-valuetext")).toBe(canceled);
});

test("hovering phone-width flame spans keeps ancestor scroll positions", async () => {
	await page.viewport(390, 844);
	const { api } = traceApi();
	await renderTraces(api, `&trace=${traceId}`);
	await expect.element(flame().getByRole("button", { name: /^payment POST \/payments\/authorize,/ })).toBeVisible();
	await flame().hover({ position: { x: 30, y: 30 } });
	const ancestors = () => {
		const result: number[] = [];
		for (let node = flame().element().parentElement; node; node = node.parentElement) result.push(node.scrollTop);
		return result;
	};
	const before = ancestors();
	await flame().hover({ position: { x: 200, y: 40 } });
	expect(ancestors()).toEqual(before);
});
