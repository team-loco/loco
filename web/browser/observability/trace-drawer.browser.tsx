import { create } from "@bufbuild/protobuf";
import { timestampMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import {
	ObservabilityService,
	TraceLinkTargetSchema,
	TraceLinkedFromSchema,
	TraceSpanLinkSchema,
	TraceSpanSchema,
} from "@gen/loco/observability/v1/observability_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { afterEach, expect, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import {
	linkedSpan,
	linkedTrace,
	renderTraces,
	rootName,
	stack,
	start,
	traceApi,
	traceId,
	drawer,
	flame,
	gatewayName,
	gatewayTraceSpans,
	traceRow,
	traceSpans,
	wholeTrace,
} from "./trace-fixture";

const failing = () => flame().getByRole("button", { name: /^payment POST \/payments\/authorize, .*error$/ });
const attributes = () => drawer().getByRole("region", { name: "Span attributes" });
afterEach(() => vi.restoreAllMocks());

test("span selection keeps status, exception details, stack copy and keyboard attribute tabs", async () => {
	const { api, spans } = traceApi();
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	const { router } = await renderTraces(api, `&trace=${traceId}`);
	await expect.element(flame().getByRole("button")).toHaveLength(14);
	await expect.element(drawer().getByRole("region", { name: "Selected span" })).not.toBeInTheDocument();
	await failing().click();
	await expect.element(attributes().getByRole("tab", { name: "Links", exact: true })).not.toBeInTheDocument();
	await expect.element(failing()).toHaveAttribute("aria-pressed", "true");
	await expect.poll(() => router.state.location.search).toContain(`span=${spans[10]!.spanId}`);
	await expect
		.element(drawer().getByText("Payment authorization timed out after 90 ms", { exact: true }))
		.toBeVisible();
	await expect.element(drawer().getByText(stack, { exact: true })).toBeVisible();
	await drawer().getByRole("button", { name: "Copy stack trace", exact: true }).click();
	expect(copy).toHaveBeenLastCalledWith(stack);
	const details = drawer().getByRole("region", { name: "Span details" });
	for (const text of ["21% of trace", "+168ms", "Charge · attempt 1", "payment", spans[10]!.spanId])
		await expect.element(details.getByText(text, { exact: true })).toBeVisible();
	for (const title of ["HTTP", "Server", "Other"])
		await expect.element(attributes().getByRole("heading", { name: title, exact: true })).toBeVisible();
	await attributes().getByRole("tab", { name: "Telemetry", exact: true }).click();
	await userEvent.keyboard("{ArrowLeft}");
	await expect.element(attributes().getByRole("tab", { name: "Loco", exact: true })).toHaveFocus();
	await userEvent.keyboard("{Enter}");
	await expect.element(attributes().getByRole("tabpanel", { name: "Loco", exact: true })).toBeVisible();
	await attributes().getByRole("tab", { name: "Telemetry", exact: true }).click();
	for (const text of ["service.version", "@opentelemetry/instrumentation-http"])
		await expect.element(attributes().getByText(text, { exact: true })).toBeVisible();
	await expect
		.element(attributes().getByRole("button", { name: "Only traces with this value: scope.name", exact: true }))
		.toBeDisabled();
	await attributes().getByRole("tab", { name: "Attributes", exact: true }).click();
	for (const action of ["Only", "Hide"])
		await expect
			.element(
				attributes().getByRole("button", {
					name: `${action} traces with this value: http.response.status_code`,
					exact: true,
				}),
			)
			.toBeEnabled();
	for (const [name, status] of [
		[/^cart EmptyCart,/, "Unset"],
		[/^checkout oteldemo/, "OK"],
	] as const) {
		await flame().getByRole("button", { name }).click();
		await expect
			.element(details.getByRole("definition").filter({ hasText: new RegExp(`^${status}$`) }))
			.toMatchTextContent(status);
		await expect.element(drawer().getByRole("region", { name: "Selected span" })).toMatchTextContent(status);
	}
});

test("a trace too large to return whole says how much of it is shown", async () => {
	const healthy = traceSpans().filter((span) => span.statusCode !== "Error");
	const { api } = traceApi(healthy, {
		spanCount: 120_000n,
		durationNanos: 855_200_000n,
		errorCount: 3n,
	});
	await renderTraces(api, `&trace=${traceId}`);
	await expect
		.element(
			drawer().getByText("Showing the first 12 of 120,000 spans. This trace is too large to show in full.", {
				exact: true,
			}),
		)
		.toBeVisible();
	await expect.element(flame().getByRole("button")).toHaveLength(12);
	await expect.element(drawer().getByRole("banner").getByText("Error", { exact: true })).toBeVisible();
	await expect.element(drawer().getByText("855ms", { exact: true })).toBeVisible();
	await expect.element(drawer().getByText("Time spent per resource in the spans shown", { exact: true })).toBeVisible();
	await expect.element(drawer().getByRole("button", { name: "2+ linked spans", exact: true })).toBeVisible();
	const details = drawer().getByRole("region", { name: "Span details" });
	await expect.element(details.getByText(/^at most /)).toBeVisible();
	await expect.element(details.getByText("50% of trace", { exact: true })).toBeVisible();
	await drawer().getByRole("button", { name: "This span", exact: true }).click();
	await expect
		.element(drawer().getByText("No logs from this span or its children among the spans shown.", { exact: true }))
		.toBeVisible();
	const window = api.requests(ObservabilityService, "queryLogs").at(-1)!.params!;
	expect(timestampMs(window.endTime!) - start).toBeGreaterThanOrEqual(855 + 5 * 60_000);
	await drawer().getByRole("button", { name: "More for this trace" }).click();
	await expect.element(page.getByText("First 12 of 120,000 spans, OTLP shape", { exact: true })).toBeVisible();
});

test("a span over the size limit says its attributes are left out", async () => {
	const spans = traceSpans();
	spans[0]!.spanAttributes = {};
	spans[0]!.resourceAttributes = {};
	spans[0]!.detailsOmitted = true;
	spans[10]!.spanAttributes = {};
	const { api } = traceApi(spans);
	await renderTraces(api, `&trace=${traceId}`);
	const omitted = drawer().getByText(
		"This span is over 1 MiB, too large to show its status message, attributes, events and links.",
	);
	await expect.element(omitted).toBeVisible();
	for (const name of ["Attributes", "Loco", "Telemetry"]) {
		await attributes().getByRole("tab", { name, exact: true }).click();
		await expect.element(attributes().getByRole("tabpanel", { name, exact: true })).toBeInTheDocument();
		await expect.element(attributes().getByText(/recorded\.$/)).not.toBeInTheDocument();
	}
	await failing().click();
	await expect.element(omitted).not.toBeInTheDocument();
	await expect.element(attributes().getByText("No attributes recorded.", { exact: true })).toBeVisible();
	await attributes().getByRole("tab", { name: "Loco", exact: true }).click();
	await expect.element(attributes().getByText("No Loco attributes recorded.", { exact: true })).toBeVisible();
});

test("copies the trace ID, OTLP JSON and selected link and downloads with the trace filename", async () => {
	const { api } = traceApi();
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	const download = vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
		this: HTMLAnchorElement,
	) {
		expect(this.download).toBe(`trace-${traceId}.json`);
		expect(this.href).toMatch(/^blob:/);
	});
	await renderTraces(api, `&trace=${traceId}&span=000000000000000b`);
	const chip = drawer().getByRole("button", { name: `Copy trace ID ${traceId}`, exact: true });
	await expect.element(chip).toMatchTextContent(`Trace${traceId.slice(0, 8)}`);
	await chip.hover();
	await expect.element(page.getByText(traceId, { exact: true })).toBeVisible();
	await userEvent.pointer({ coords: { x: 0, y: 0 } });
	await expect.element(page.getByText(traceId, { exact: true })).not.toBeInTheDocument();
	await chip.click();
	expect(copy).toHaveBeenLastCalledWith(traceId);
	const more = drawer().getByRole("button", { name: "More for this trace" });
	await more.click();
	await expect.element(page.getByRole("menuitem")).toHaveLength(4);
	expect(
		page
			.getByRole("menuitem")
			.elements()
			.map((item) => item.textContent),
	).toEqual([
		"Logs for this traceFilter logs by trace",
		"Copy as JSON14 spans, OTLP shape",
		`Download JSONtrace-${traceId.slice(0, 8)}….json`,
		"Copy linkThis trace and span",
	]);
	await page.getByRole("menuitem", { name: /^Copy as JSON/ }).click();
	const exported = JSON.parse(copy.mock.lastCall![0]) as {
		resourceSpans: { scopeSpans: { spans: { spanId: string; events: unknown[] }[] }[] }[];
	};
	const exportedSpans = exported.resourceSpans.flatMap((r) => r.scopeSpans.flatMap((s) => s.spans));
	expect(exportedSpans).toHaveLength(14);
	expect(exportedSpans.find((s) => s.spanId === "000000000000000b")?.events).toHaveLength(2);
	await more.click();
	await page.getByRole("menuitem", { name: /^Copy link/ }).click();
	expect(copy).toHaveBeenLastCalledWith(window.location.href);
	expect(new URL(copy.mock.lastCall![0]).searchParams.get("span")).toBe("000000000000000b");
	await more.click();
	await page.getByRole("menuitem", { name: /^Download JSON/ }).click();
	expect(download).toHaveBeenCalledOnce();
	await expect.element(page.getByText(`Downloaded trace-${traceId.slice(0, 8)}.json`, { exact: true })).toBeVisible();
});

test("expands the resource ranking and clears a pinned resource", async () => {
	const { api } = traceApi();
	await renderTraces(api, `&trace=${traceId}`);
	const ranking = drawer().getByRole("group", { name: "Time spent per resource" });
	const labels = ranking.getByRole("button").filter({ hasText: /\(<?\d+%\)/ });
	await expect.element(labels).toHaveLength(4);
	await ranking.getByRole("button", { name: "+7 more", exact: true }).click();
	await expect.element(labels).toHaveLength(11);
	await expect.element(ranking.getByRole("button").filter({ hasText: "valkey" })).toBeVisible();
	await ranking.getByRole("button", { name: "Show fewer" }).click();
	await expect.element(labels).toHaveLength(4);
	await expect.element(ranking.getByRole("button").filter({ hasText: "valkey" })).not.toBeInTheDocument();
	const payment = ranking.getByRole("button").filter({ hasText: /^payment/ });
	await payment.click();
	await expect.element(payment).toHaveAttribute("aria-pressed", "true");
	await drawer().getByRole("button", { name: "Show all resources" }).click();
	await expect.element(payment).toHaveAttribute("aria-pressed", "false");
});

test("separates logical services on one resource and the gateway in the trace ranking", async () => {
	const spans = gatewayTraceSpans();
	const { api } = traceApi(spans);
	await renderTraces(api, `&trace=${traceId}`);
	const dialog = page.getByRole("dialog", { name: "POST", exact: true });
	const labels = dialog
		.getByRole("group", { name: "Time spent per resource" })
		.getByRole("button")
		.filter({ hasText: /\(<?\d+%\)/ });
	await dialog.getByRole("button", { name: /^\+\d+ more/ }).click();
	await expect.element(labels).toHaveLength(new Set(spans.map((span) => span.serviceName)).size);
	await expect.element(labels.filter({ hasText: /^checkout \(cart\)/ })).toBeVisible();
	const payment = labels.filter({ hasText: /^checkout \(payment\)/ });
	await payment.click();
	await expect.element(payment).toHaveAttribute("aria-pressed", "true");
	await expect.element(labels.filter({ hasText: /^checkout \(cart\)/ })).toHaveAttribute("aria-pressed", "false");
	await expect.element(labels.filter({ hasText: new RegExp(`^${gatewayName}\\d`) })).toBeVisible();
	await expect.element(labels.filter({ hasText: /^checkout \(frontend-proxy\)/ })).toBeVisible();
	const flameGraph = dialog.getByRole("region", { name: "Flame graph" });
	await expect.element(flameGraph.getByRole("button", { name: /^loco-gateway POST upstream, / })).toBeVisible();
	await expect
		.element(flameGraph.getByRole("button", { name: /^checkout \(frontend-proxy\) POST \/api\/checkout, / }).first())
		.toBeVisible();
});

test("zooms a span, moves the overview with keys, resets, and traverses the waterfall", async () => {
	const { api, spans } = traceApi();
	const { router } = await renderTraces(api, `&trace=${traceId}`);
	const overview = drawer().getByRole("slider", { name: "Trace overview" });
	await expect.element(overview).not.toBeInTheDocument();
	await failing().dblClick();
	await expect.element(overview).toBeVisible();
	const before = overview.element().getAttribute("aria-valuetext");
	await overview.click();
	await userEvent.keyboard("{ArrowLeft}");
	await expect.element(overview).not.toHaveAttribute("aria-valuetext", before!);
	await drawer().getByRole("button", { name: "Reset zoom", exact: true }).click();
	await expect.element(overview).not.toBeInTheDocument();
	await drawer().getByRole("button", { name: "Waterfall", exact: true }).click();
	const waterfall = drawer().getByRole("region", { name: "Waterfall" });
	await expect.poll(() => waterfall.element().querySelectorAll("[data-span]").length).toBe(14);
	await waterfall
		.getByRole("button", { name: `Collapse ${rootName}`, exact: true })
		.first()
		.click();
	await expect.poll(() => waterfall.element().querySelectorAll("[data-span]").length).toBe(1);
	await expect.element(waterfall).toMatchTextContent("+13");
	await waterfall.getByRole("button", { name: `Expand ${rootName}`, exact: true }).click();
	await expect.poll(() => waterfall.element().querySelectorAll("[data-span]").length).toBe(14);
	await page.elementLocator(waterfall.element().querySelector("[data-span]")!).click();
	await userEvent.keyboard("{ArrowDown}");
	expect(waterfall.element().querySelectorAll("[data-span]")[1]).toBe(document.activeElement);
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("span")).toBe(spans[1]!.spanId);
	await userEvent.keyboard("j");
	expect(waterfall.element().querySelectorAll("[data-span]")[2]).toBe(document.activeElement);
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("span")).toBe(spans[2]!.spanId);
	await userEvent.keyboard("k");
	expect(waterfall.element().querySelectorAll("[data-span]")[1]).toBe(document.activeElement);
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("span")).toBe(spans[1]!.spanId);
	await waterfall.getByRole("separator", { name: "Resize span column" }).click();
	await userEvent.keyboard("{ArrowRight}");
	await expect
		.element(waterfall.getByRole("separator", { name: "Resize span column" }))
		.toHaveAttribute("aria-valuenow", "356");
	const hint = drawer().getByText("Drag the time axis or double-click a span to zoom", { exact: true });
	await expect.element(hint).not.toBeInTheDocument();
	await drawer().getByRole("button", { name: "Flame graph", exact: true }).click();
	await expect.element(hint).toBeVisible();
});

test("span links select within a trace and open another trace with zoom reset", async () => {
	const spans = traceSpans();
	const { api } = traceApi(spans, {
		linkedTo: [
			create(TraceLinkTargetSchema, {
				traceId: linkedTrace,
				spanId: linkedSpan,
				name: "Linked product lookup",
				serviceName: spans[5]!.serviceName,
				startTime: spans[5]!.startTime,
				durationNanos: 12_000_000n,
				statusCode: "Error",
			}),
		],
	});
	const { router } = await renderTraces(api, `&trace=${traceId}`);
	const linking = flame().getByRole("button", { name: /^payment Charge · attempt 2,/ });
	await linking.click();
	await attributes().getByRole("tab", { name: "Links", exact: true }).click();
	const links = drawer().getByRole("region", { name: "Span links" });
	await expect.element(links.getByRole("listitem")).toHaveLength(2);
	await expect.element(links).toMatchTextContent("link.reason");
	await expect.element(links.getByRole("link").first()).toMatchTextContent(spans[5]!.name);
	await expect.element(links.getByRole("link").nth(1)).toMatchTextContent("Linked product lookup");
	const other = links.getByRole("listitem").nth(1);
	for (const text of [spans[5]!.serviceName, "12ms", "Error"])
		await expect.element(other.getByText(text, { exact: true })).toBeVisible();
	expect(api.requests(ObservabilityService, "getTrace").map((request) => request.params?.traceId)).not.toContain(
		linkedTrace,
	);
	await links.getByRole("link").first().click();
	await expect.poll(() => router.state.location.search).toContain(`span=${spans[5]!.spanId}`);
	await linking.dblClick();
	await expect.element(drawer().getByRole("button", { name: "Reset zoom", exact: true })).toBeVisible();
	await attributes().getByRole("tab", { name: "Links", exact: true }).click();
	await links.getByRole("link").nth(1).click();
	const linked = page.getByRole("dialog", { name: "Linked product lookup", exact: true });
	await expect.element(linked).toBeVisible();
	await expect.poll(() => router.state.location.search).toContain(`span=${linkedSpan}`);
	expect(api.requests(ObservabilityService, "getTrace").at(-1)?.params?.traceId).toBe(linkedTrace);
	await expect.element(linked.getByRole("button", { name: "Reset zoom", exact: true })).not.toBeInTheDocument();
	await router.navigate(-1);
	await drawer().getByRole("button", { name: "2 linked spans", exact: true }).click();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("span")).toBe(spans[11]!.spanId);
	await expect
		.element(attributes().getByRole("tab", { name: "Links", exact: true }))
		.toHaveAttribute("aria-selected", "true");
});

test("links whose targets the API did not resolve show their IDs and the lookup cap", async () => {
	const spans = traceSpans();
	spans[11]!.links.push(create(TraceSpanLinkSchema, {}));
	const { api } = traceApi(spans, { linkedToTruncated: true });
	await renderTraces(api, `&trace=${traceId}`);
	await flame()
		.getByRole("button", { name: /^payment Charge · attempt 2,/ })
		.click();
	await attributes().getByRole("tab", { name: "Links", exact: true }).click();
	const region = drawer().getByRole("region", { name: "Span links" });
	const links = region.getByRole("listitem");
	await expect.element(links.nth(1)).toMatchTextContent(`${linkedTrace}, ${linkedSpan}`);
	await expect.element(links.nth(2)).toMatchTextContent("No trace ID, no span ID");
	await expect
		.element(region.getByText("Only the first spans this trace links to show details.", { exact: true }))
		.toBeVisible();
});

test("lists the spans of other traces that link to a span and opens one", async () => {
	const spans = traceSpans();
	const { api } = traceApi(spans, {
		linkedFrom: [
			create(TraceLinkedFromSchema, {
				targetSpanId: spans[0]!.spanId,
				traceId: linkedTrace,
				spanId: linkedSpan,
				name: "placement.reconcile",
				serviceName: "loco-controller",
				startTime: spans[0]!.startTime,
				durationNanos: 12_000_000n,
				statusCode: "Error",
			}),
		],
		linkedFromTruncated: true,
	});
	const { router } = await renderTraces(api, `&trace=${traceId}`);
	await drawer().getByRole("button", { name: "3+ linked spans", exact: true }).click();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("span")).toBe(spans[0]!.spanId);
	await expect
		.element(attributes().getByRole("tab", { name: "Links", exact: true }))
		.toHaveAttribute("aria-selected", "true");
	await expect.element(drawer().getByRole("region", { name: "Span links" })).not.toBeInTheDocument();
	const linkedFrom = drawer().getByRole("region", { name: "Linked from" });
	await expect.element(linkedFrom.getByRole("listitem")).toHaveLength(1);
	for (const text of ["placement.reconcile", "loco-controller", "12ms", "Error"])
		await expect.element(linkedFrom.getByText(text, { exact: true })).toBeVisible();
	await expect
		.element(linkedFrom.getByText("Only the earliest spans that link to this trace are shown.", { exact: true }))
		.toBeVisible();
	await linkedFrom.getByRole("link").click();
	await expect.element(page.getByRole("dialog", { name: "Linked product lookup", exact: true })).toBeVisible();
	await expect.poll(() => router.state.location.search).toContain(`span=${linkedSpan}`);
	expect(api.requests(ObservabilityService, "getTrace").at(-1)?.params?.traceId).toBe(linkedTrace);
});

test("a span with links both ways lists each kind and the header counts only shown links", async () => {
	const spans = traceSpans();
	const linkingSpan = (targetSpanId: string, spanId: string) =>
		create(TraceLinkedFromSchema, {
			targetSpanId,
			traceId: linkedTrace,
			spanId,
			name: "placement.reconcile",
			serviceName: "loco-controller",
			startTime: spans[11]!.startTime,
		});
	const { api } = traceApi(spans, {
		linkedFrom: [linkingSpan(spans[11]!.spanId, linkedSpan), linkingSpan("9".repeat(16), "8".repeat(16))],
	});
	const { router } = await renderTraces(api, `&trace=${traceId}`);
	await drawer().getByRole("button", { name: "3 linked spans", exact: true }).click();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("span")).toBe(spans[11]!.spanId);
	const outgoing = drawer().getByRole("region", { name: "Span links" });
	await expect.element(outgoing.getByRole("heading", { name: "Links to", exact: true })).toBeVisible();
	await expect.element(outgoing.getByRole("listitem")).toHaveLength(2);
	const incoming = drawer().getByRole("region", { name: "Linked from" });
	await expect.element(incoming.getByRole("heading", { name: "Linked from", exact: true })).toBeVisible();
	await expect.element(incoming.getByRole("listitem")).toHaveLength(1);
	await expect.element(incoming.getByText("placement.reconcile", { exact: true })).toBeVisible();
});

for (const [action, query] of [
	["Only", "http.response.status_code:504"],
	["Hide", "-http.response.status_code:504"],
]) {
	test(`${action} filters by the selected attribute and closes the drawer`, async () => {
		const { api } = traceApi();
		await renderTraces(api, `&trace=${traceId}`);
		await failing().click();
		await attributes()
			.getByRole("button", { name: `${action} traces with this value: http.response.status_code`, exact: true })
			.click();
		await expect.element(drawer()).not.toBeInTheDocument();
		await expect.poll(() => api.requests(ObservabilityService, "listTraces").at(-1)?.params?.query).toBe(query);
	});
}

test("retries a failed trace and keeps its ID copyable", async () => {
	const { api, spans } = traceApi();
	let failed = true;
	api.on(ObservabilityService, {
		getTrace: () => {
			if (failed) throw new ConnectError("Trace read failed", Code.Internal);
			return wholeTrace(spans);
		},
	});
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	await renderTraces(api, `&trace=${traceId}`);
	const empty = page.getByRole("dialog", { name: "Trace", exact: true });
	await expect.element(empty.getByRole("heading", { name: "Couldn’t load this trace" })).toBeVisible();
	await expect.element(empty).toMatchTextContent("ObservabilityService/GetTrace");
	await empty.getByRole("button", { name: `Copy trace ID ${traceId}`, exact: true }).click();
	expect(copy).toHaveBeenLastCalledWith(traceId);
	failed = false;
	await empty.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.element(drawer()).toBeVisible();
});

test("distinguishes expired traces and invalid IDs and shows retention guidance", async () => {
	const { api } = traceApi();
	api.on(ObservabilityService, { getTrace: () => ({ spans: [] }) });
	api.on(WorkspaceService, { getWorkspace: () => ({ workspace: { effectiveRetention: { traceDays: 9 } } }) });
	const { router } = await renderTraces(api, `&trace=${traceId}`);
	await expect.element(page.getByRole("heading", { name: "This trace is no longer available" })).toBeVisible();
	await expect
		.element(
			page.getByText("Traces are kept for 9 days. It may also have been dropped before it was stored.", {
				exact: true,
			}),
		)
		.toBeVisible();
	await expect.element(page.getByRole("button", { name: "More for this trace" })).not.toBeInTheDocument();
	await router.navigate(`${router.state.location.pathname}?view=traces&env=production&trace=4bf92f35`);
	await expect.element(page.getByRole("heading", { name: "Trace not found", exact: true })).toBeVisible();
	await expect.element(page.getByText(/The trace ID looks invalid/)).toBeVisible();
	expect(api.requests(ObservabilityService, "getTrace")).toHaveLength(1);
	await page.getByRole("button", { name: "Back to traces", exact: true }).click();
	await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
});

test("a missing span falls back to the root and explains its absence", async () => {
	const { api } = traceApi();
	await renderTraces(api, `&trace=${traceId}&span=ffffffffffffffff`);
	await expect.element(drawer().getByText("The selected span is unavailable.", { exact: true })).toBeVisible();
	await expect.element(drawer().getByRole("region", { name: "Span details" })).toMatchTextContent("frontend-proxy");
});

test("recent traces poll changing responses until the arrival window ends, then stop", async () => {
	vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
	vi.setSystemTime(start + 1000);
	try {
		const { api, spans } = traceApi();
		let reads = 0;
		api.on(ObservabilityService, {
			getTrace: () =>
				wholeTrace(
					++reads === 1
						? spans
						: [...spans, create(TraceSpanSchema, { ...spans[5]!, spanId: "late", name: "Late exported span" })],
				),
		});
		await renderTraces(api, `&trace=${traceId}`);
		const notice = drawer().getByText("Spans may still be arriving", { exact: false });
		await expect.element(notice).toBeVisible();
		await vi.advanceTimersByTimeAsync(5000);
		await expect.element(flame().getByRole("button", { name: /Late exported span/ })).toBeVisible();
		expect(api.requests(ObservabilityService, "getTrace").length).toBeGreaterThan(1);
		await vi.advanceTimersByTimeAsync(30_000);
		await expect.element(notice).not.toBeInTheDocument();
		const count = api.requests(ObservabilityService, "getTrace").length;
		await vi.advanceTimersByTimeAsync(20_000);
		expect(api.requests(ObservabilityService, "getTrace")).toHaveLength(count);
	} finally {
		vi.useRealTimers();
	}
});

test("zero-duration and 3001-span traces remain selectable and zoomable", async () => {
	const { api, spans } = traceApi();
	let large = false;
	api.on(ObservabilityService, {
		getTrace: () =>
			wholeTrace(
				large
					? [
							spans[0]!,
							...Array.from({ length: 3000 }, (_, i) =>
								create(TraceSpanSchema, { ...spans[5]!, parentSpanId: spans[0]!.spanId, spanId: `extra-${i}` }),
							),
						]
					: [create(TraceSpanSchema, { ...spans[0]!, durationNanos: 0n })],
			),
	});
	const { router } = await renderTraces(api, `&trace=${traceId}`);
	await flame().getByRole("button").first().click();
	await expect.poll(() => router.state.location.search).toContain(`span=${spans[0]!.spanId}`);
	await drawer().getByRole("button", { name: "Close", exact: true }).click();
	large = true;
	await traceRow().click();
	await expect.element(flame().getByRole("button")).toHaveLength(3001);
	await flame().getByRole("button").first().hover();
	await userEvent.wheel(flame().getByRole("button").first(), { delta: { y: -400 } });
	await expect.element(drawer().getByRole("button", { name: "Reset zoom", exact: true })).toBeVisible();
});

for (const [action, query] of [
	["Only", "resource:checkout"],
	["Hide", "-resource:checkout checkout"],
]) {
	test(`${action} filters the mapped resource while retaining search text`, async () => {
		const { api, spans } = traceApi();
		for (const span of spans) span.resourceId = "res-1";
		const text = action === "Hide" ? "&q=checkout" : "";
		await renderTraces(api, `&trace=${traceId}${text}`);
		await drawer()
			.getByRole("region", { name: "Span details" })
			.getByRole("button", { name: `${action} traces with this value: resource`, exact: true })
			.click();
		await expect.element(drawer()).not.toBeInTheDocument();
		await expect.poll(() => api.requests(ObservabilityService, "listTraces").at(-1)?.params?.query).toBe(query);
	});
}

test("a long root name keeps trace-ID copy usable on a phone", async () => {
	await page.viewport(390, 844);
	const { api, spans } = traceApi();
	const name = "flagd.evaluation.v2.Service/ResolveBoolean";
	spans[0]!.name = name;
	spans[0]!.serviceName = "resource-00000000-0000-4000-8000-000000000001";
	spans[0]!.resourceAttributes["service.name"] = "resource-00000000-0000-4000-8000-000000000001";
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	await renderTraces(api, `&trace=${traceId}`);
	const phone = page.getByRole("dialog", { name, exact: true });
	await expect.element(phone.getByRole("heading", { name, exact: true })).toBeVisible();
	await phone.getByRole("button", { name: `Copy trace ID ${traceId}`, exact: true }).click();
	expect(copy).toHaveBeenLastCalledWith(traceId);
	await phone
		.getByRole("region", { name: "Span attributes" })
		.getByRole("tab", { name: "Telemetry", exact: true })
		.click();
	await expect
		.element(
			phone
				.getByRole("region", { name: "Span attributes" })
				.getByText("resource-00000000-0000-4000-8000-000000000001", { exact: true }),
		)
		.toBeVisible();
	expect(document.documentElement.scrollWidth).toBeLessThanOrEqual(innerWidth);
});

test("every span of a 114-span response is represented", async () => {
	const { api, spans } = traceApi();
	spans.push(
		...Array.from({ length: 100 }, (_, i) =>
			create(TraceSpanSchema, { ...spans[5]!, spanId: (i + 256).toString(16).padStart(16, "0"), name: `Lookup ${i}` }),
		),
	);
	await renderTraces(api, `&trace=${traceId}`);
	await expect.element(flame().getByRole("button")).toHaveLength(114);
});

for (const canceled of [false, true])
	test(`surfaces ${canceled ? "cancellation causes" : "upstream HTTP responses"} outside status messages`, async () => {
		const { api, spans } = traceApi();
		const failed = spans[10]!;
		failed.kind = "Client";
		failed.statusMessage = canceled ? "context canceled\ncontext canceled" : "";
		failed.spanAttributes = canceled
			? { "context.cause": "HTTP request ended: context canceled" }
			: { "http.response.status_code": "401" };
		failed.events = [];
		await renderTraces(api, `&trace=${traceId}&span=${failed.spanId}`);
		const message = canceled
			? "HTTP request ended: context canceled"
			: "Upstream service responded with HTTP status code 401.";
		await expect
			.element(drawer().getByRole("region", { name: "Span diagnostics" }).getByText(message, { exact: true }))
			.toBeVisible();
	});
