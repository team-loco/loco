import { create } from "@bufbuild/protobuf";
import { LogLevel, LogEntrySchema, ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { renderTraces, rootName, stamp, traceApi, traceId } from "./trace-fixture";

const drawer = () => page.getByRole("dialog", { name: rootName, exact: true });
const flame = () => drawer().getByRole("region", { name: "Flame graph" });

function logsApi() {
	const fixture = traceApi();
	const entries = [
		[0, "Trace started", 0],
		[172, "Payment request failed", 10],
		[35, "Product lookup complete", 5],
	] as const;
	fixture.api.on(ObservabilityService, {
		queryLogs: () => ({
			entries: entries.map(([offset, body, span]) =>
				create(LogEntrySchema, {
					timestamp: offset === 0 ? { ...stamp(0), nanos: stamp(0).nanos + 456 } : stamp(offset),
					body,
					level: span === 10 ? LogLevel.ERROR : LogLevel.INFO,
					traceId,
					spanId: fixture.spans[span]!.spanId,
					resourceId: "res-1",
				}),
			),
		}),
	});
	return fixture;
}

test("trace logs load once, keep nanosecond offsets, link hover and marker selection, and filter a subtree", async () => {
	const { api, spans } = logsApi();
	for (const span of spans) span.resourceId = "res-1";
	const { router } = await renderTraces(api, `&trace=${traceId}`);
	await expect.element(drawer()).toBeVisible();
	await expect
		.element(drawer().getByRole("link", { name: "checkout (frontend-proxy)", exact: true }))
		.toHaveAttribute("href", "/org/org-1/wks/ws-1/resource/res-1");
	const logs = drawer().getByRole("region", { name: "Logs in this trace" });
	const payment = logs.getByRole("button", { name: "Open log: Payment request failed" });
	await expect.element(payment).toBeVisible();
	await expect.element(logs.getByRole("button", { name: "Open log: Trace started" })).toMatchTextContent("+333ns");
	expect(api.requests(ObservabilityService, "queryLogs")).toHaveLength(1);
	expect(api.requests(ObservabilityService, "queryLogs")[0]).toMatchObject({
		query: `@trace:${traceId}`,
		environmentId: "env-production",
	});
	const failing = flame().getByRole("button", { name: /^checkout \(payment\) POST \/payments\/authorize,/ });
	await expect.element(failing).not.toHaveAttribute("data-linked", "true");
	await payment.hover();
	await expect.element(failing).toHaveAttribute("data-linked", "true");
	payment.element().dispatchEvent(new MouseEvent("mouseout", { bubbles: true }));
	await expect.element(failing).not.toHaveAttribute("data-linked", "true");
	await payment.hover({ position: { x: 20, y: 10 } });
	await expect.element(failing).toHaveAttribute("data-linked", "true");
	const marker = drawer().getByRole("button", { name: /^Log at .*Payment request failed$/ });
	await marker.hover();
	await expect.element(page.getByRole("tooltip")).toMatchTextContent("Payment request failed");
	expect(marker.element().getAttribute("title")).toBeNull();
	await userEvent.pointer({ coords: { x: 0, y: 0 } });
	await expect.element(page.getByRole("tooltip")).not.toBeInTheDocument();
	await marker.click();
	await expect.poll(() => router.state.location.search).toContain(`span=${spans[10]!.spanId}`);
	const detail = drawer().getByRole("complementary", { name: "Log line" });
	await expect.element(detail).toBeVisible();
	await expect.element(detail.getByRole("button", { name: /^Add .* as a column$/ })).not.toBeInTheDocument();
	await detail.getByRole("button", { name: "Close", exact: true }).click();
	await drawer().getByRole("button", { name: "This span", exact: true }).click();
	await expect.element(logs.getByRole("button")).toHaveLength(1);
	await flame()
		.getByRole("button", { name: /^checkout \(currency\) Convert/ })
		.click();
	await expect.element(logs.getByText("No logs from this span or its children.", { exact: true })).toBeVisible();
	await flame()
		.getByRole("button", { name: /^checkout oteldemo/ })
		.click();
	await expect.element(logs.getByRole("button")).toHaveLength(2);
	expect(api.requests(ObservabilityService, "queryLogs")).toHaveLength(1);
});

test("bottom panel resizes with keys, collapses, persists and navigates tabs with the keyboard", async () => {
	const { api } = logsApi();
	await page.viewport(1280, 800);
	await renderTraces(api, `&trace=${traceId}`);
	const resize = drawer().getByRole("separator", { name: "Resize bottom panel" });
	await expect.element(resize).toBeVisible();
	const before = Number(resize.element().getAttribute("aria-valuenow"));
	await resize.click();
	await userEvent.keyboard("{ArrowDown}");
	await expect.element(resize).toHaveAttribute("aria-valuenow", String(before - 24));
	await userEvent.keyboard("{ArrowUp}");
	await expect.element(resize).toHaveAttribute("aria-valuenow", String(before));
	await drawer().getByRole("button", { name: "Collapse bottom panel" }).click();
	await expect.element(resize).not.toBeInTheDocument();
	await expect.element(drawer().getByRole("tablist", { name: "Trace bottom panel", exact: true })).toBeVisible();
	await expect.element(drawer().getByRole("region", { name: "Logs in this trace" })).not.toBeInTheDocument();
	const saved = JSON.parse(localStorage.getItem("loco-layout")!) as Record<string, unknown>;
	expect(saved["trace.bottomCollapsed"]).toBe(true);
	await drawer().getByRole("button", { name: "Close", exact: true }).click();
	await page.getByRole("row", { name: `Open trace ${rootName}`, exact: true }).click();
	await expect.element(drawer().getByRole("button", { name: "Expand bottom panel" })).toBeVisible();
	await drawer().getByRole("button", { name: "Expand bottom panel" }).click();
	await drawer().getByRole("tab", { name: "Infrastructure", exact: true }).click();
	await userEvent.keyboard("{ArrowLeft}");
	await expect.element(drawer().getByRole("tab", { name: /^Events/ })).toHaveFocus();
	await userEvent.keyboard("{ArrowLeft}");
	await expect.element(drawer().getByRole("tab", { name: /^Logs / })).toHaveFocus();
	await userEvent.keyboard("{Enter}");
	await expect.element(drawer().getByRole("tab", { name: /^Logs / })).toHaveAttribute("aria-selected", "true");
	await userEvent.keyboard("{ArrowRight}{ArrowRight}{Enter}");
	await expect.element(drawer().getByRole("tabpanel", { name: "Infrastructure", exact: true })).toBeVisible();
});

test("span hover and selection preserve mounted logs and their scroll position", async () => {
	const { api, spans } = logsApi();
	localStorage.setItem("loco-clock", "12");
	api.on(ObservabilityService, {
		queryLogs: () => ({
			entries: Array.from({ length: 33 }, (_, i) =>
				create(LogEntrySchema, {
					timestamp: stamp(i),
					traceId,
					spanId: spans[0]!.spanId,
					body: `Proxy filler ${i}`,
					level: LogLevel.INFO,
				}),
			),
		}),
	});
	await renderTraces(api, `&trace=${traceId}`);
	await expect
		.element(drawer().getByRole("button", { name: "Open log: Proxy filler 32", exact: true }))
		.toBeInTheDocument();
	const scroll = drawer().element().querySelector<HTMLElement>("[data-trace-log-scroll]")!;
	scroll.scrollTop = scroll.scrollHeight;
	const position = scroll.scrollTop;
	expect(position).toBeGreaterThan(0);
	const rows = [...scroll.querySelectorAll("[data-log-key]")];
	for (const index of [10, 5, 0]) {
		const bar = page.elementLocator(flame().element().querySelector(`[data-span-id="${spans[index]!.spanId}"]`)!);
		await bar.hover();
		await bar.click();
		expect(scroll.scrollTop).toBe(position);
		const mounted = [...scroll.querySelectorAll("[data-log-key]")];
		expect(mounted).toHaveLength(rows.length);
		for (const [rowIndex, row] of mounted.entries()) expect(row).toBe(rows[rowIndex]);
	}
	expect(rows[0]!.firstElementChild!.textContent).toMatch(/(AM|PM)$/);
});

for (const action of ["around", "level", "trace-menu", "open-in-logs"] as const) {
	test(`${action} opens the log view with the trace and requested filter`, async () => {
		const { api } = logsApi();
		const { router } = await renderTraces(api, `&trace=${traceId}`);
		await expect.element(drawer()).toBeVisible();
		if (action === "trace-menu") {
			await drawer().getByRole("button", { name: "More for this trace", exact: true }).click();
			await page.getByRole("menuitem", { name: /^Logs for this trace/ }).click();
		} else if (action === "open-in-logs") {
			await drawer()
				.getByRole("button", { name: /^Open in Logs/ })
				.click();
		} else {
			await drawer()
				.getByRole("button", { name: /^Log at .*Payment request failed$/ })
				.click();
			const detail = drawer().getByRole("complementary", { name: "Log line" });
			if (action === "around") {
				await detail.getByRole("button", { name: "More for this line", exact: true }).click();
				await page.getByRole("menuitem", { name: /^Logs around this line/ }).click();
			} else {
				await detail.getByRole("button", { name: "Only level error", exact: true }).click();
			}
		}
		await expect.poll(() => new URLSearchParams(router.state.location.search).get("view")).toBe("logs");
		const query = new URLSearchParams(router.state.location.search).get("q");
		expect(query).toContain(`@trace:${traceId}`);
		if (action === "level") expect(query).toContain("@level:error");
	});
}
