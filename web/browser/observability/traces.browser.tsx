import { create, toBinary } from "@bufbuild/protobuf";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { BadRequestSchema, ErrorInfoSchema } from "@gen/google/rpc/error_details_pb";
import { Code, ConnectError } from "@connectrpc/connect";
import { ObservabilityService, TraceOrder } from "@gen/loco/observability/v1/observability_pb";
import { cleanup } from "vitest-browser-react";
import { expect, onTestFinished, test, vi } from "vitest";
import { cdp, page, userEvent } from "vitest/browser";
import { renderTraces, stamp, traceApi, traceId, drawer, flame, traceRow } from "./trace-fixture";

const search = () => page.getByRole("combobox", { name: "Search and filter" });

test("trace list keeps root names and paths, descending time, totals and keyboard row navigation", async () => {
	const { api } = traceApi();
	const { router } = await renderTraces(api);
	await expect.element(traceRow()).toBeVisible();
	await expect.element(traceRow()).toMatchTextContent("Error");
	await expect.element(page.getByRole("row", { name: "Open trace GET", exact: true })).toMatchTextContent("GET /quote");
	await expect.element(page.getByRole("heading", { name: "Traces", level: 1 })).toBeVisible();
	await expect
		.element(page.getByRole("columnheader", { name: "Time", exact: true }))
		.toHaveAttribute("aria-sort", "descending");
	await expect.element(page.getByRole("button", { name: /^All\s*7$/ })).toBeVisible();
	await expect.element(page.getByRole("button", { name: /^Errors\s*1$/ })).toBeVisible();
	expect(api.requests(ObservabilityService, "listTraces")[0]?.params).toMatchObject({
		orderBy: TraceOrder.START_TIME,
		descending: true,
	});
	await expect.element(traceRow()).toHaveAttribute("aria-selected", "false");
	await traceRow().click({ position: { x: 20, y: 10 } });
	await expect.element(drawer()).toBeVisible();
	expect(drawer().element().contains(document.activeElement)).toBe(true);
	await expect.poll(() => router.state.location.search).toContain(`trace=${traceId}`);
	await drawer().getByRole("button", { name: "Close", exact: true }).click();
	await traceRow().click();
	await userEvent.keyboard("{ArrowDown}");
	await expect.poll(() => router.state.location.search).not.toContain(`trace=${traceId}`);
	await userEvent.keyboard("{ArrowUp}");
	await expect.poll(() => router.state.location.search).toContain(`trace=${traceId}`);
	await drawer().getByRole("button", { name: "Close", exact: true }).click();
	traceRow().element().focus();
	await userEvent.keyboard("{Enter}");
	await expect.element(drawer()).toBeVisible();
});

test("the empty trace list keeps its filter content in view while its columns scroll", async () => {
	await page.viewport(390, 844);
	onTestFinished(async () => {
		await page.viewport(1280, 720);
	});
	const { api } = traceApi();
	api.on(ObservabilityService, { listTraces: () => ({}), queryTraceBuckets: () => ({}) });
	const filter = `span:${"checkout-".repeat(60)}missing`;
	await renderTraces(api, `&q=${filter}`);
	const table = page.getByRole("table", { name: "Traces", exact: true });
	const clear = table.getByRole("button", { name: "Clear filters", exact: true });
	await expect.element(clear).toBeVisible();
	const scroller = table.element().parentElement!;
	const content = [table.getByText(filter, { exact: true }), clear];
	const contentFits = () => {
		const bounds = scroller.getBoundingClientRect();
		return content.every((item) => {
			const { left, right } = item.element().getBoundingClientRect();
			return left >= bounds.left && right <= bounds.right;
		});
	};
	expect(scroller.scrollWidth).toBeGreaterThan(scroller.clientWidth);
	expect(contentFits()).toBe(true);
	scroller.scrollLeft = scroller.scrollWidth;
	expect(contentFits()).toBe(true);
});

test("reopening a trace requests late spans and whole-trace reads keep environment scope without resource filters", async () => {
	const { api, spans } = traceApi();
	await renderTraces(api);
	await traceRow().click();
	await expect.element(drawer()).toBeVisible();
	await page.getByRole("dialog").getByRole("button", { name: "Close", exact: true }).click();
	spans.push({ ...spans[5]!, spanId: "late", name: "Late exported span" });
	await traceRow().click();
	await expect.element(flame().getByRole("button", { name: /Late exported span/ })).toBeVisible();
	expect(api.requests(ObservabilityService, "getTrace")).toHaveLength(2);
	for (const request of api.requests(ObservabilityService, "getTrace"))
		expect(request.scope).toMatchObject({ environmentId: "env-production", resourceIds: [] });
});

test("a shared trace URL uses the staging environment ID instead of the stored production choice", async () => {
	const { api } = traceApi();
	localStorage.setItem("loco:env:v1:ws-1", "production");
	const { router } = await renderTraces(api, `&env=env-staging&trace=${traceId}`);
	await expect.element(drawer()).toBeVisible();
	await expect.poll(() => new URLSearchParams(router.state.location.search).getAll("env").at(-1)).toBe("staging");
	for (const method of ["getTrace", "listTraces", "queryTraceBuckets"] as const) {
		const requests = api.requests(ObservabilityService, method);
		expect(requests.length).toBeGreaterThan(0);
		for (const request of requests) expect(request.scope?.environmentId).toBe("env-staging");
	}
	expect(api.requests(ObservabilityService, "queryLogs")[0]?.scope?.environmentId).toBe("env-staging");
});

test("token paging, sorting, column resize and error filters send the selected values and frozen bounds", async () => {
	const { api, summaries } = traceApi();
	const all = [
		...summaries,
		...Array.from({ length: 60 }, (_, i) => ({
			...summaries[1]!,
			traceId: String(i).padStart(32, "f"),
			rootSpanName: `Paged trace ${i}`,
		})),
	];
	api.on(ObservabilityService, {
		listTraces: (req) => {
			const rows = req.params!.query.includes("status:error") ? all.slice(0, 1) : all;
			const offset = Number(req.params!.pageToken);
			return {
				summaries: rows.slice(offset, offset + req.params!.pageSize),
				nextPageToken: offset + req.params!.pageSize < rows.length ? String(offset + req.params!.pageSize) : "",
			};
		},
		queryTraceBuckets: (req) => ({
			total: { traceCount: req.params!.query.includes("status:error") ? 1n : 67n, errorCount: 1n },
		}),
	});
	const { router } = await renderTraces(api);
	await expect.element(page.getByText("1–25 of 67", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("row", { name: /^Open trace / })).toHaveLength(25);
	const first = api.requests(ObservabilityService, "listTraces")[0]!;
	await page.getByRole("button", { name: "Next page", exact: true }).click();
	await expect.element(page.getByText("26–50 of 67", { exact: true })).toBeVisible();
	expect(api.requests(ObservabilityService, "listTraces").at(-1)?.params?.pageToken).toBe("25");
	await page.getByRole("button", { name: "Next page", exact: true }).click();
	await expect.element(page.getByText("51–67 of 67", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("row", { name: /^Open trace / })).toHaveLength(17);
	await expect.element(page.getByRole("button", { name: "Next page", exact: true })).toBeDisabled();
	for (const [label, order] of [
		["Duration", TraceOrder.DURATION],
		["Root span", TraceOrder.OPERATION],
		["Resource", TraceOrder.RESOURCE],
		["Status", TraceOrder.STATUS],
		["Spans", TraceOrder.SPAN_COUNT],
	] as const) {
		await page.getByRole("button", { name: label, exact: true }).click();
		await expect
			.poll(() => api.requests(ObservabilityService, "listTraces").at(-1)?.params)
			.toMatchObject({
				pageToken: "",
				orderBy: order,
				descending: true,
				startTime: first.params!.startTime,
				endTime: first.params!.endTime,
			});
		await page.getByRole("button", { name: label, exact: true }).click();
		await expect.poll(() => api.requests(ObservabilityService, "listTraces").at(-1)?.params?.descending).toBe(false);
	}
	const column = page.getByRole("columnheader", { name: "Root span", exact: true });
	const width = column.element().getBoundingClientRect().width;
	page.getByRole("separator", { name: "Resize Root span" }).element().focus();
	await userEvent.keyboard("{ArrowRight}");
	await expect.poll(() => router.state.location.search).toMatch(/widths=span/);
	await expect.poll(() => Math.abs(column.element().getBoundingClientRect().width - width - 16)).toBeLessThanOrEqual(1);
	const buckets = api.requests(ObservabilityService, "queryTraceBuckets").length;
	const reads = api.requests(ObservabilityService, "listTraces").length;
	await page.getByRole("button", { name: /^Errors/ }).click();
	await expect.poll(() => api.requests(ObservabilityService, "listTraces").at(-1)?.params?.query).toBe("status:error");
	await expect.element(page.getByRole("button", { name: /^All\s*67$/ })).toBeVisible();
	expect(api.requests(ObservabilityService, "queryTraceBuckets")).toHaveLength(buckets + 1);
	expect(api.requests(ObservabilityService, "queryTraceBuckets").at(-1)?.params?.query).toBe("status:error");
	expect(api.requests(ObservabilityService, "listTraces")).toHaveLength(reads + 1);
	await expect.element(page.getByText("1–1 of 1", { exact: true })).toBeVisible();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("q")).toBe("status:error");
});

test("a rejected old page token recovers to the first page", async () => {
	let flashedError = false;
	const observer = new MutationObserver(() => {
		if (document.body.innerText.includes("Couldn’t load traces")) flashedError = true;
	});
	observer.observe(document.body, { childList: true, subtree: true, characterData: true });
	onTestFinished(() => {
		observer.disconnect();
	});
	const { api, summaries } = traceApi();
	api.on(ObservabilityService, {
		listTraces: (req) => {
			if (req.params!.pageToken === "stale") throw new ConnectError("invalid page_token", Code.InvalidArgument);
			return { summaries };
		},
	});
	const { router } = await renderTraces(api, "&page=stale");
	await expect.element(traceRow()).toBeVisible();
	await expect.poll(() => router.state.location.search).not.toContain("stale");
	expect(api.requests(ObservabilityService, "listTraces").map((r) => r.params!.pageToken)).toEqual(["stale", ""]);
	expect(flashedError).toBe(false);
	await expect
		.element(page.getByRole("heading", { name: "Couldn’t load traces", exact: true }))
		.not.toBeInTheDocument();
});

for (const query of ["products", "duration:>100", "trace:invalid"]) {
	test(`submits query ${query} without rewriting it`, async () => {
		const { api } = traceApi();
		await renderTraces(api, `&q=${encodeURIComponent(query)}`);
		await expect.element(traceRow()).toBeVisible();
		if (query === "duration:>100")
			await expect.element(page.getByRole("button", { name: "Remove duration >100", exact: true })).toBeVisible();
		expect(api.requests(ObservabilityService, "listTraces").at(-1)?.params?.query).toBe(query);
	});
}

test("empty onboarding and unavailable storage have different actions", async () => {
	const { api } = traceApi();
	let unavailable = false;
	api.on(ObservabilityService, {
		listTraces: () => {
			if (unavailable) throw new ConnectError("Trace storage is temporarily unavailable", Code.Unavailable);
			return { summaries: [] };
		},
	});
	await renderTraces(api);
	await expect.element(page.getByText("No traces collected", { exact: true })).toBeVisible();
	await expect.element(search()).not.toBeInTheDocument();
	await page.getByRole("tab", { name: "Python", exact: true }).click();
	await expect.element(page.getByText("opentelemetry-instrument python app.py", { exact: false })).toBeVisible();
	unavailable = true;
	await page.getByRole("button", { name: "Refresh", exact: true }).click();
	await expect.element(page.getByRole("heading", { name: "Couldn’t load traces", exact: true })).toBeVisible();
	await expect.element(page.getByText("Trace storage is temporarily unavailable", { exact: false })).toBeVisible();
	await expect.element(page.getByText("ObservabilityService/ListTraces", { exact: true })).toBeVisible();
});

test("recent trace searches persist per view and support pinning and individual removal", async () => {
	vi.useFakeTimers({ toFake: ["Date", "setTimeout", "clearTimeout"], shouldAdvanceTime: true });
	try {
		const { api } = traceApi();
		const { router } = await renderTraces(api, "&q=checkout");
		await expect.element(search()).toHaveValue("checkout");
		await vi.advanceTimersByTimeAsync(1500);
		await page.getByRole("button", { name: "Pin this search" }).click();
		await expect.element(page.getByText("Pinned", { exact: true })).toBeVisible();
		await router.navigate(`${router.state.location.pathname}?view=traces&env=production`);
		await search().click();
		const suggestions = page.getByRole("listbox", { name: "Suggestions" });
		await expect.element(suggestions.getByRole("option").filter({ hasText: "checkout" })).toHaveLength(1);
		await suggestions.getByRole("button", { name: "Unpin checkout" }).click();
		await suggestions.getByRole("button", { name: "Remove checkout" }).click();
		await expect.element(suggestions.getByRole("option").filter({ hasText: "checkout" })).not.toBeInTheDocument();
		await search().fill("chec");
		await expect.element(suggestions.getByRole("option", { name: /^Search root span names for “chec”/ })).toBeVisible();
		const hint = page.getByText("duration:>500", { exact: true });
		await expect.element(hint).toBeVisible();
		await expect
			.element(page.elementLocator(hint.element().parentElement!))
			.toMatchTextContent(/duration:>500\s*spans:>5\s*compare/);
		await expect.element(page.getByRole("button", { name: "Pin this search" })).not.toBeInTheDocument();
		await search().fill("");
		await userEvent.keyboard("{Escape}");
		await expect.element(page.getByRole("button", { name: "Pin this search" })).not.toBeInTheDocument();
	} finally {
		vi.useRealTimers();
	}
});

test("the filter box offers span name and span count with count comparisons", async () => {
	const { api } = traceApi();
	const { router } = await renderTraces(api);
	await search().click();
	const suggestions = page.getByRole("listbox", { name: "Suggestions" });
	await expect.element(suggestions.getByRole("option", { name: /^span\s*Span name/ })).toBeVisible();
	await expect.element(suggestions.getByRole("option", { name: /^spans\s*Span count/ })).toBeVisible();
	await search().fill("spans:");
	for (const value of [">5", ">20", ">50"]) {
		await expect.element(suggestions.getByRole("option", { name: new RegExp(`^spans:${value}$`) })).toBeVisible();
	}
	await suggestions.getByRole("option", { name: /^spans:>5$/ }).click();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("q")).toBe("spans:>5");
});

test("stored staging becomes a shareable URL and reopening it overrides a different stored environment", async () => {
	const { api } = traceApi();
	localStorage.setItem("loco:env:v1:ws-1", "staging");
	const { router } = await renderTraces(api, `&trace=${traceId}`);
	await expect.element(drawer()).toBeVisible();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("env")).toBe("staging");
	expect(api.requests(ObservabilityService, "getTrace")[0]?.scope?.environmentId).toBe("env-staging");
	const shared = router.state.location.search;
	await cleanup();
	localStorage.setItem("loco:env:v1:ws-1", "production");
	const reopened = traceApi();
	await renderTraces(reopened.api, shared);
	await expect.element(drawer()).toBeVisible();
	expect(reopened.api.requests(ObservabilityService, "getTrace")[0]?.scope?.environmentId).toBe("env-staging");
});

test("retention restricts time presets and refresh moves the frozen request window", async () => {
	history.pushState(null, "", `${location.pathname}?history-sentinel=before-range`);
	history.pushState(null, "", location.pathname);
	const { api } = traceApi();
	const { router } = await renderTraces(api, "&q=history-anchor");
	await expect.element(traceRow()).toBeVisible();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("env")).toBe("production");
	const previous = location.href;
	const first = api.requests(ObservabilityService, "listTraces")[0]!;
	await page.getByRole("button", { name: /^Past 15 minutes / }).click();
	await expect
		.element(page.getByRole("group", { name: "Presets" }).getByRole("button", { name: /Past 2 days/ }))
		.not.toBeInTheDocument();
	await page
		.getByRole("group", { name: "Presets" })
		.getByRole("button", { name: /Past hour/ })
		.click();
	await expect.poll(() => router.state.location.search).toContain("range=1h");
	history.back();
	await expect.poll(() => location.href).toBe(previous);
	await expect.poll(() => router.state.location.search).not.toContain("range=1h");
	await page.getByRole("button", { name: "Refresh", exact: true }).click();
	await expect
		.poll(() => api.requests(ObservabilityService, "listTraces").at(-1)?.params?.startTime)
		.not.toEqual(first.params!.startTime);
});

test("retry keeps the trace error and spinner in place until the request settles", async () => {
	const { api, summaries } = traceApi();
	const failedRetry = api.hold<Record<string, never>>();
	const recoveredRetry = api.hold<{ summaries: typeof summaries }>();
	let reads = 0;
	api.on(ObservabilityService, {
		listTraces: async () => {
			reads += 1;
			if (reads === 1) throw new ConnectError("Invalid request.", Code.InvalidArgument);
			if (reads === 2) return await failedRetry.response;
			return await recoveredRetry.response;
		},
	});
	await renderTraces(api);
	const error = page.getByRole("alert");
	const retry = page.getByRole("button", { name: "Retry", exact: true });
	await expect.element(error).toMatchTextContent("Couldn’t load traces");
	await retry.click();
	await expect.poll(() => reads).toBe(2);
	const retrying = page.getByRole("button", { name: /Retrying$/ });
	await expect.element(retrying).toHaveAttribute("aria-disabled", "true");
	await expect.element(retrying.getByRole("status", { name: "Loading" })).toBeVisible();
	await expect.element(error).toMatchTextContent("Couldn’t load traces");
	await expect.element(page.getByRole("region", { name: "Trace list", exact: true })).not.toBeInTheDocument();
	failedRetry.fail(new ConnectError("Invalid request.", Code.InvalidArgument));
	await expect.element(retry).toBeEnabled();
	await retry.click();
	await expect.poll(() => reads).toBe(3);
	await expect.element(retrying).toHaveAttribute("aria-disabled", "true");
	recoveredRetry.release({ summaries });
	await expect.element(traceRow()).toBeVisible();
	await expect.element(error).not.toBeInTheDocument();
});

test("query syntax errors keep the list and overview usable", async () => {
	const { api, summaries } = traceApi();
	const corrected = api.hold<{ summaries: typeof summaries }>();
	const error = new ConnectError("unclosed (", Code.InvalidArgument);
	error.details.push(
		{
			type: BadRequestSchema.typeName,
			value: toBinary(
				BadRequestSchema,
				create(BadRequestSchema, { fieldViolations: [{ field: "query", description: "unclosed (" }] }),
			),
		},
		{
			type: ErrorInfoSchema.typeName,
			value: toBinary(
				ErrorInfoSchema,
				create(ErrorInfoSchema, { reason: "QUERY_SYNTAX", metadata: { position: "1" } }),
			),
		},
	);
	api.on(ObservabilityService, {
		listTraces: async (req) => {
			if (req.params!.query === "(((") throw error;
			return await corrected.response;
		},
	});
	await renderTraces(api, "&q=(((");
	await expect.element(page.getByRole("alert")).toMatchTextContent("unclosed (");
	await expect.element(page.getByRole("region", { name: "Trace list", exact: true })).toBeVisible();
	await expect.element(page.getByRole("region", { name: "Overview", exact: true })).toBeVisible();
	await expect
		.element(page.getByRole("heading", { name: "Couldn’t load traces", exact: true }))
		.not.toBeInTheDocument();
	await search().fill("checkout");
	await userEvent.keyboard("{Enter}");
	await expect.poll(() => api.requests(ObservabilityService, "listTraces").at(-1)?.params?.query).toBe("checkout");
	await expect.element(page.getByRole("alert")).not.toBeInTheDocument();
	corrected.release({ summaries });
	await expect.element(traceRow()).toBeVisible();
});

test("histogram readouts, brushing and reset change time bounds without adding a duration filter", async () => {
	const { api } = traceApi();
	api.on(ObservabilityService, {
		queryTraceBuckets: (req) => {
			const first = Number(req.params!.startTime!.seconds);
			const last = Number(req.params!.endTime!.seconds);
			const width = req.params!.intervalSeconds;
			const starts = Array.from({ length: Math.floor((last - first) / width) + 1 }, (_, i) => first + i * width);
			return {
				buckets: starts.map((seconds, i) => ({
					startTime: { seconds: BigInt(seconds) },
					traceCount: BigInt(i + 2),
					errorCount: BigInt(i % 2),
					p50DurationNanos: BigInt(i + 1) * 20_000_000n,
					p95DurationNanos: BigInt(i + 1) * 90_000_000n,
				})),
				total: { traceCount: 7n, errorCount: 1n, p50DurationNanos: 42_000_000n, p95DurationNanos: 360_000_000n },
			};
		},
	});
	await page.viewport(1280, 800);
	const { router } = await renderTraces(api);
	const chart = page.getByRole("img", { name: /^Traces per \d+-second bucket, 7 in range with 1 errors/ });
	await expect.element(chart).toBeVisible();
	await expect.element(page.getByText("360ms", { exact: true })).toBeVisible();
	await expect.element(page.getByText("14% errors", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("img", { name: /^p50 and p95 trace duration/ })).toBeVisible();
	const box = chart.element().getBoundingClientRect();
	await chart.hover({ position: { x: box.width - 2, y: box.height / 2 } });
	await expect.element(page.getByRole("tooltip")).toHaveLength(2);
	const request = api.requests(ObservabilityService, "queryTraceBuckets")[0]!;
	const lastIndex = Math.floor(
		Number(request.params!.endTime!.seconds - request.params!.startTime!.seconds) / request.params!.intervalSeconds,
	);
	for (const tip of page.getByRole("tooltip").elements()) {
		expect(tip.textContent).toContain(
			`Traces${lastIndex + 2}Errors${lastIndex % 2}p50${(lastIndex + 1) * 20}msp95${(((lastIndex + 1) * 90) / 1000).toFixed(1)}s`,
		);
		expect(tip.textContent).toMatch(/\d\d:\d\d(:\d\d)?–\d\d:\d\d(:\d\d)?/);
	}
	await userEvent.pointer([
		{ target: chart, coords: { x: 2, y: 2 }, keys: "[MouseLeft>]" },
		{ target: chart, coords: { x: box.width * 0.8, y: box.height * 0.8 } },
		{ keys: "[/MouseLeft]" },
	]);
	await expect.poll(() => router.state.location.search).toContain("from=");
	expect(api.requests(ObservabilityService, "queryTraceBuckets").at(-1)?.params?.query).not.toContain("duration:");
	await page.getByRole("button", { name: "Reset zoom", exact: true }).click();
	await expect.poll(() => router.state.location.search).not.toContain("from=");
	await expect.element(page.getByRole("button", { name: "Reset zoom", exact: true })).not.toBeInTheDocument();
});

test("dates identify older traces and every row keeps its status and span count", async () => {
	vi.useFakeTimers({ toFake: ["Date"] });
	const noon = new Date();
	noon.setHours(12, 0, 0, 0);
	vi.setSystemTime(noon);
	try {
		const { api, summaries } = traceApi();
		for (const summary of summaries) summary.startTime = timestampFromDate(noon);
		summaries[6]!.startTime = { ...summaries[6]!.startTime!, seconds: summaries[6]!.startTime!.seconds - 3n * 86400n };
		await renderTraces(api);
		const list = page.getByRole("region", { name: "Trace list", exact: true });
		const rows = list.getByRole("row", { name: /^Open trace / });
		await expect.element(rows).toHaveLength(7);
		await expect.element(rows.nth(6)).toMatchTextContent(/^[A-Z][a-z]{2} \d+, \d\d:\d\d/);
		await expect.element(rows.first()).not.toMatchTextContent(/^[A-Z][a-z]{2} \d+, /);
		for (const row of rows.elements()) {
			expect(row.textContent).toMatch(/:\d\d(OK|Error).*\d$/);
		}
	} finally {
		vi.useRealTimers();
	}
});

test("recent searches stay in their view, discard a quickly cleared query, and clear all persisted entries", async () => {
	await page.viewport(414, 896);
	vi.useFakeTimers({ toFake: ["Date", "setTimeout", "clearTimeout"], shouldAdvanceTime: true });
	try {
		const { api } = traceApi();
		api.on(ObservabilityService, {
			queryLogs: () => ({ entries: [{ body: "Checkout complete", resourceId: "res-1", timestamp: stamp(0) }] }),
		});
		const { router } = await renderTraces(api, "&q=checkout");
		await expect.element(search()).toHaveValue("checkout");
		await vi.advanceTimersByTimeAsync(1500);
		await router.navigate(`${router.state.location.pathname}?view=traces&env=production&q=quick`);
		await expect.element(search()).toHaveValue("quick");
		await page.getByRole("button", { name: "Clear", exact: true }).click();
		await vi.advanceTimersByTimeAsync(1500);
		await search().click();
		const suggestions = page.getByRole("listbox", { name: "Suggestions" });
		await expect.element(suggestions.getByRole("option").filter({ hasText: "checkout" })).toHaveLength(1);
		await expect.element(suggestions.getByRole("option").filter({ hasText: "quick" })).toHaveLength(0);
		await userEvent.keyboard("{Escape}");
		await router.navigate(`${router.state.location.pathname}?view=logs&env=production&live=0`);
		await search().click();
		await expect.element(suggestions.getByRole("option").filter({ hasText: "checkout" })).toHaveLength(0);
		await userEvent.keyboard("{Escape}");
		await router.navigate(`${router.state.location.pathname}?view=traces&env=production`);
		await search().click();
		await expect.element(suggestions.getByRole("option").filter({ hasText: "checkout" })).toHaveLength(1);
		const clear = page.getByRole("button", { name: "Clear recent searches", exact: true });
		await expect.element(clear).toBeVisible();
		window.scrollBy(0, clear.element().getBoundingClientRect().top - 8);
		await expect.element(search()).not.toBeInViewport();
		await expect.element(clear).toBeInViewport({ ratio: 1 });
		// `clear.click()` scrolls the page before it presses, so the mouse is driven directly.
		const button = clear.element().getBoundingClientRect();
		const mouse = {
			x: button.x + button.width / 2,
			y: button.y + button.height / 2,
			button: "left" as const,
			clickCount: 1,
		};
		await cdp().send("Input.dispatchMouseEvent", { ...mouse, type: "mousePressed" });
		await cdp().send("Input.dispatchMouseEvent", { ...mouse, type: "mouseReleased" });
		await expect.element(suggestions.getByRole("option").filter({ hasText: "checkout" })).toHaveLength(0);
		await userEvent.keyboard("{Escape}");
		await router.navigate(`${router.state.location.pathname}?view=logs&env=production&live=0`);
		await router.navigate(`${router.state.location.pathname}?view=traces&env=production`);
		await search().click();
		await expect.element(suggestions.getByRole("option").filter({ hasText: "checkout" })).toHaveLength(0);
	} finally {
		vi.useRealTimers();
	}
});

test("a shared span link restores its selection and query after changing the time bounds", async () => {
	const { api, spans } = traceApi();
	const { router } = await renderTraces(api, `&trace=${traceId}&span=${spans[10]!.spanId}&q=checkout`);
	const chosen = flame().getByRole("button", { name: /POST \/payments\/authorize,/ });
	await expect.element(chosen).toHaveAttribute("aria-pressed", "true");
	const shared = router.state.location.search;
	await drawer().getByRole("button", { name: "Close", exact: true }).click();
	await page.getByRole("button", { name: /^Past 15 minutes / }).click();
	await page
		.getByRole("group", { name: "Presets" })
		.getByRole("button", { name: /Past hour/ })
		.click();
	await expect
		.poll(() => {
			const request = api.requests(ObservabilityService, "listTraces").at(-1)!;
			return Number(request.params!.endTime!.seconds - request.params!.startTime!.seconds);
		})
		.toBe(3600);
	const reads = api.requests(ObservabilityService, "listTraces").length;
	await cleanup();
	const restored = await renderTraces(api, shared);
	await expect.element(chosen).toHaveAttribute("aria-pressed", "true");
	await expect
		.element(drawer().getByRole("region", { name: "Selected span" }))
		.toMatchTextContent("POST /payments/authorize");
	expect(new URLSearchParams(restored.router.state.location.search).get("q")).toBe("checkout");
	await expect.poll(() => api.requests(ObservabilityService, "listTraces").length).toBeGreaterThan(reads);
	expect(api.requests(ObservabilityService, "listTraces").at(-1)?.params?.query).toBe("checkout");
});

test("an unknown resource link is sent to the API without dropping its name", async () => {
	const { api } = traceApi();
	await renderTraces(api, "&r=not-a-resource");
	await expect.element(traceRow()).toBeVisible();
	expect(api.requests(ObservabilityService, "listTraces").at(-1)?.params?.query).toBe("resource:not-a-resource");
});

test("trace names expose their HTTP path source and label gateway traces without changing recorded names", async () => {
	const { api, summaries } = traceApi();
	api.on(ObservabilityService, {
		listTraces: () => ({
			summaries: [
				{
					...summaries[0]!,
					rootSpanName: "GET",
					httpPath: "/cart/:id",
					httpPathSource: "http.route",
					platformComponents: ["loco-gateway"],
					resourceId: "res-1",
				},
				{ ...summaries[1]!, rootSpanName: "checkout", httpPath: "/checkout", httpPathSource: "url.path" },
				{ ...summaries[2]!, rootSpanName: "GET", httpPath: "/unknown", httpPathSource: "" },
			],
		}),
	});
	const { router } = await renderTraces(api);
	const unknown = page.getByRole("row", { name: "Open trace GET", exact: true }).filter({ hasText: "/unknown" });
	await expect.element(unknown.getByText("GET /unknown", { exact: true })).toBeVisible();
	const gateway = page.getByRole("row", { name: "Open trace GET", exact: true }).filter({ hasText: "/cart/:id" });
	await expect.element(gateway.getByText("Loco gateway", { exact: true })).toBeVisible();
	await expect.element(gateway.getByText("checkout", { exact: true })).toBeVisible();
	await gateway.getByText("GET /cart/:id", { exact: true }).hover();
	await expect.element(page.getByRole("tooltip")).toHaveTextContent("Path from http.route. The span is called GET.");
	const app = page.getByRole("row", { name: "Open trace checkout", exact: true });
	await expect.element(app.getByText("Loco gateway", { exact: true })).not.toBeInTheDocument();
	await app.getByText("checkout /checkout", { exact: true }).hover();
	await expect.element(page.getByRole("tooltip")).toHaveTextContent("Path from url.path. The span is called checkout.");
	await unknown.getByText("GET /unknown", { exact: true }).hover();
	await expect.element(page.getByRole("tooltip")).not.toBeInTheDocument();
	const name = gateway.getByRole("button", { name: "GET /cart/:id", exact: true });
	await page.getByRole("heading", { name: "Traces", exact: true }).hover();
	name.element().focus();
	await userEvent.keyboard("{Shift>}{Tab}{/Shift}{Tab}");
	await expect.element(page.getByRole("tooltip")).toHaveTextContent("Path from http.route. The span is called GET.");
	await name.click();
	expect(new URLSearchParams(router.state.location.search).get("trace")).toBe(summaries[0]!.traceId);
});

const endMs = (r: { params?: { endTime?: { seconds: bigint; nanos: number } | undefined } | undefined }) =>
	Number(r.params!.endTime!.seconds) * 1000 + r.params!.endTime!.nanos / 1_000_000;

test("Live advances trace reads and Pause holds the current window", async () => {
	vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
	try {
		const { api } = traceApi();
		const { router } = await renderTraces(api);
		await expect.element(traceRow()).toBeVisible();
		const list = () => api.requests(ObservabilityService, "listTraces").at(-1)!;
		const buckets = () => api.requests(ObservabilityService, "queryTraceBuckets").at(-1)!;
		await page.elementLocator(document.querySelector("[data-time-range-picker]")!).click();
		await page.getByRole("button", { name: "Live", exact: true }).click();
		await expect.poll(() => new URLSearchParams(router.state.location.search).get("live")).toBe("1");
		await userEvent.keyboard("{Escape}");
		const before = endMs(list());
		await vi.advanceTimersByTimeAsync(5000);
		await expect.poll(() => endMs(list())).toBeGreaterThan(before);
		await expect.poll(() => endMs(buckets())).toBeGreaterThan(before);
		await expect.element(traceRow()).toBeVisible();
		await page.elementLocator(document.querySelector("[data-time-range-picker]")!).click();
		await page.getByRole("button", { name: "Pause", exact: true }).click();
		await expect.poll(() => new URLSearchParams(router.state.location.search).get("live")).toBeNull();
		await userEvent.keyboard("{Escape}");
		const paused = endMs(list());
		await vi.advanceTimersByTimeAsync(10000);
		expect(endMs(list())).toBe(paused);
	} finally {
		vi.useRealTimers();
	}
});

test("rows stay on screen while a Live refresh loads", async () => {
	vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
	try {
		const { api, summaries } = traceApi();
		const held = api.hold<{ summaries: typeof summaries }>();
		let holding = false;
		api.on(ObservabilityService, {
			listTraces: async () => (holding ? await held.response : { summaries }),
		});
		await renderTraces(api, "&live=1");
		await expect.element(traceRow()).toBeVisible();
		const reads = api.requests(ObservabilityService, "listTraces").length;
		holding = true;
		await vi.advanceTimersByTimeAsync(5000);
		await expect.poll(() => api.requests(ObservabilityService, "listTraces").length).toBeGreaterThan(reads);
		await expect.element(traceRow()).toBeVisible();
		await expect.element(page.getByRole("button", { name: "Next page", exact: true })).toBeDisabled();
		await vi.advanceTimersByTimeAsync(15000);
		expect(api.requests(ObservabilityService, "listTraces")).toHaveLength(reads + 1);
		holding = false;
		held.release({ summaries });
	} finally {
		vi.useRealTimers();
	}
});

test("moving to another results page pauses Live", async () => {
	const { api, summaries } = traceApi();
	const all = [
		...summaries,
		...Array.from({ length: 30 }, (_, i) => ({
			...summaries[1]!,
			traceId: String(i).padStart(32, "f"),
			rootSpanName: `Paged trace ${i}`,
		})),
	];
	api.on(ObservabilityService, {
		listTraces: (req) => {
			const offset = Number(req.params!.pageToken);
			return {
				summaries: all.slice(offset, offset + req.params!.pageSize),
				nextPageToken: offset + req.params!.pageSize < all.length ? String(offset + req.params!.pageSize) : "",
			};
		},
	});
	const { router } = await renderTraces(api, "&live=1");
	const next = page.getByRole("button", { name: "Next page", exact: true });
	await expect.element(next).toBeEnabled();
	await next.click();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("page")).not.toBeNull();
	expect(new URLSearchParams(router.state.location.search).get("live")).toBeNull();
});

test("zooming the histogram to an absolute range pauses Live", async () => {
	const { api } = traceApi();
	await page.viewport(1280, 800);
	const { router } = await renderTraces(api, "&live=1");
	const chart = page.getByRole("img", { name: /^Traces per \d+-second bucket/ });
	await expect.element(chart).toBeVisible();
	const box = chart.element().getBoundingClientRect();
	await userEvent.pointer([
		{ target: chart, coords: { x: 2, y: 2 }, keys: "[MouseLeft>]" },
		{ target: chart, coords: { x: box.width * 0.8, y: box.height * 0.8 } },
		{ keys: "[/MouseLeft]" },
	]);
	await expect.poll(() => router.state.location.search).toContain("from=");
	expect(new URLSearchParams(router.state.location.search).get("live")).toBeNull();
});

test("turning Live on with an absolute range switches to a relative range of the same length", async () => {
	const { api } = traceApi();
	const to = Date.now() - 3_600_000;
	const { router } = await renderTraces(api, `&from=${to - 1_800_000}&to=${to}`);
	await expect.element(traceRow()).toBeVisible();
	await page.elementLocator(document.querySelector("[data-time-range-picker]")!).click();
	await page.getByRole("button", { name: "Live", exact: true }).click();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("live")).toBe("1");
	const params = new URLSearchParams(router.state.location.search);
	expect(params.get("from")).toBeNull();
	expect(params.get("range")).toBe("30m");
});

test("Live stays off after Earlier and Later move the window", async () => {
	vi.useFakeTimers({ toFake: ["Date"] });
	const { api } = traceApi();
	const { router } = await renderTraces(api, "&live=1");
	await expect.element(traceRow()).toBeVisible();
	const live = () => new URLSearchParams(router.state.location.search).get("live");
	await page.getByRole("button", { name: "Earlier", exact: true }).click();
	await expect.poll(() => router.state.location.search).toContain("from=");
	await expect.poll(live).toBeNull();
	vi.setSystemTime(Date.now() - 1000);
	await page.getByRole("button", { name: "Later", exact: true }).click();
	await expect.poll(() => router.state.location.search).not.toContain("from=");
	expect(live()).toBeNull();
});

test("Live stays off after a zoom is reset", async () => {
	const { api } = traceApi();
	await page.viewport(1280, 800);
	const { router } = await renderTraces(api, "&live=1");
	const chart = page.getByRole("img", { name: /^Traces per \d+-second bucket/ });
	await expect.element(chart).toBeVisible();
	const box = chart.element().getBoundingClientRect();
	await userEvent.pointer([
		{ target: chart, coords: { x: 2, y: 2 }, keys: "[MouseLeft>]" },
		{ target: chart, coords: { x: box.width * 0.8, y: box.height * 0.8 } },
		{ keys: "[/MouseLeft]" },
	]);
	await expect.poll(() => router.state.location.search).toContain("from=");
	await page.getByRole("button", { name: "Reset zoom", exact: true }).click();
	await expect.poll(() => router.state.location.search).not.toContain("from=");
	expect(new URLSearchParams(router.state.location.search).get("live")).toBeNull();
});

const columnSearch = () => page.getByRole("combobox", { name: "Search columns", exact: true });
const addColumn = () => page.getByRole("button", { name: "Add a column", exact: true });
const columnReads = (api: ReturnType<typeof traceApi>["api"]) =>
	api.requests(ObservabilityService, "listTraces").filter((r) => r.params!.traceIds.length > 0);

test("trace columns offer root attribute names by namespace and read values for the listed traces", async () => {
	const { api, summaries } = traceApi();
	api.on(ObservabilityService, {
		listTraces: ({ params }) => ({
			summaries: summaries.map((summary) => ({
				...summary,
				availableAttributeKeys: params!.includeAttributeKeys
					? ["db.system", "Duration", "http.request.method", "http.response.status_code", "tenant.id"]
					: [],
				attributes: params!.attributeKeys.includes("tenant.id") ? { "tenant.id": "acme" } : {},
			})),
		}),
	});
	const { router } = await renderTraces(api);
	await expect.element(traceRow()).toBeVisible();
	expect(columnReads(api)).toHaveLength(0);
	await addColumn().click();
	await columnSearch().fill("http.");
	await expect.element(page.getByRole("group", { name: "HTTP", exact: true })).toBeVisible();
	await expect.element(page.getByRole("group", { name: "Database", exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByRole("option", { name: "http.request.method", exact: true })).toBeVisible();
	const namesRead = columnReads(api).at(-1)!.params!;
	expect(namesRead.includeAttributeKeys).toBe(true);
	expect(namesRead.traceIds).toEqual(summaries.map((s) => s.traceId).toSorted());
	await columnSearch().fill("tenant.id");
	await page.getByRole("option", { name: "tenant.id", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByRole("columnheader", { name: "tenant.id", exact: true })).toBeVisible();
	await expect.element(traceRow()).toMatchTextContent("acme");
	expect(columnReads(api).at(-1)?.params?.attributeKeys).toEqual(["tenant.id"]);
	expect(new URLSearchParams(router.state.location.search).get("traceCols")).toContain("attr:tenant.id");
	expect(api.requests(ObservabilityService, "listTraces").filter((r) => r.params!.traceIds.length === 0)).toHaveLength(
		1,
	);

	await addColumn().click();
	await columnSearch().fill("Duration");
	await expect
		.element(page.getByRole("option", { name: "Add attribute “Duration”", exact: true }))
		.not.toBeInTheDocument();
	await page.getByRole("option", { name: "Duration (attribute)", exact: true }).click();
	await page.getByRole("option", { name: "tenant.id", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByRole("columnheader", { name: "Duration (attribute)", exact: true })).toBeVisible();
	await expect.element(page.getByRole("columnheader", { name: "tenant.id", exact: true })).not.toBeInTheDocument();
	await expect.poll(() => columnReads(api).at(-1)?.params?.attributeKeys).toEqual(["Duration"]);
});

test("added attribute keys keep their case, add once and reject keys over 256 bytes", async () => {
	const { api } = traceApi();
	await renderTraces(api);
	await expect.element(traceRow()).toBeVisible();
	await addColumn().click();
	for (const key of ["duration", "tenant.id", "Tenant.ID"]) {
		await columnSearch().fill(key);
		await page.getByRole("option", { name: `Add attribute “${key}”`, exact: true }).click();
		await columnSearch().fill(key);
		await expect
			.element(page.getByRole("option", { name: `Add attribute “${key}”`, exact: true }))
			.not.toBeInTheDocument();
	}
	const reads = columnReads(api).length;
	await columnSearch().fill("界".repeat(86));
	await expect.element(page.getByRole("alert")).toMatchTextContent("Attribute keys can be at most 256 bytes.");
	await expect.element(page.getByRole("option", { name: /^Add attribute “界/ })).toBeDisabled();
	await userEvent.keyboard("{Escape}");
	for (const label of ["Duration", "duration (attribute)", "tenant.id", "Tenant.ID"])
		await expect.element(page.getByRole("columnheader", { name: label, exact: true })).toHaveLength(1);
	expect(columnReads(api).at(-1)?.params?.attributeKeys).toEqual(["duration", "tenant.id", "Tenant.ID"]);
	expect(columnReads(api).length).toBeLessThanOrEqual(reads + 1);
});

test("trace columns from the URL drop keys the API rejects and stop at 32 attribute columns", async () => {
	const { api } = traceApi();
	const keys = Array.from({ length: 33 }, (_, i) => `key${String(i)}`);
	const columns = ["when", "attr:", `attr:${"k".repeat(257)}`, ...keys.map((key) => `attr:${key}`), "attr:key0"];
	await renderTraces(api, `&traceCols=${columns.join(",")}`);
	await expect.element(traceRow()).toBeVisible();
	await expect.poll(() => columnReads(api).at(-1)?.params?.attributeKeys).toEqual(keys.slice(0, 32));
	await addColumn().click();
	await expect.element(page.getByRole("alert")).toMatchTextContent("A table shows at most 32 attribute columns.");
	await columnSearch().fill("other.key");
	await expect.element(page.getByRole("option", { name: "Add attribute “other.key”", exact: true })).toBeDisabled();
});

test("an attribute column shows a dash for a missing key, even one named like an object property", async () => {
	const { api, summaries } = traceApi();
	api.on(ObservabilityService, {
		listTraces: ({ params }) => ({
			summaries: summaries.map((summary) => ({
				...summary,
				attributes: params!.attributeKeys.length > 0 ? { empty: "" } : {},
			})),
		}),
	});
	await renderTraces(api, "&traceCols=when,attr:constructor,attr:empty");
	await expect.element(page.getByRole("columnheader", { name: "constructor", exact: true })).toBeVisible();
	await expect.element(traceRow()).toMatchTextContent("—");
	await expect.element(traceRow()).not.toMatchTextContent(/function/);
	await expect.element(traceRow().getByRole("cell", { name: "—", exact: true })).toHaveLength(1);
});

test("a slow column read keeps the list, its order and the typed search", async () => {
	const { api, summaries } = traceApi();
	const pending = api.hold<{ summaries: typeof summaries }>();
	api.on(ObservabilityService, {
		listTraces: async ({ params }) => (params!.traceIds.length > 0 ? await pending.response : { summaries }),
	});
	await renderTraces(api);
	await expect.element(traceRow()).toBeVisible();
	const rows = () =>
		page
			.getByRole("row", { name: /^Open trace / })
			.elements()
			.map((node) => node.getAttribute("aria-label"));
	const before = rows();
	await addColumn().click();
	await columnSearch().fill("ht");
	await expect.element(page.getByRole("status").filter({ hasText: "Loading columns…" })).toBeVisible();
	await expect.element(page.getByRole("option", { name: /^Add / })).not.toBeInTheDocument();
	pending.release({
		summaries: [
			{ ...summaries[0]!, traceId: "9".repeat(32), rootSpanName: "Late newer trace" },
			...summaries.map((t) => ({ ...t, availableAttributeKeys: ["http.route"], attributes: {} })),
		],
	});
	await expect.element(page.getByRole("option", { name: "http.route", exact: true })).toBeVisible();
	await expect.element(columnSearch()).toHaveValue("ht");
	expect(rows()).toEqual(before);
	expect(api.requests(ObservabilityService, "listTraces").filter((r) => r.params!.traceIds.length === 0)).toHaveLength(
		1,
	);
});

test("a failed column read shows its error above the table", async () => {
	const { api, summaries } = traceApi();
	api.on(ObservabilityService, {
		listTraces: ({ params }) => {
			if (params!.traceIds.length > 0) throw new ConnectError("attribute read failed", Code.Unavailable);
			return { summaries };
		},
	});
	await renderTraces(api, "&traceCols=when,attr:tenant.id");
	await expect.element(traceRow()).toBeVisible();
	await expect.element(page.getByRole("alert")).toMatchTextContent(/attribute read failed/i);
});

test("attribute cells stay empty while their values load, then show them", async () => {
	const { api, summaries } = traceApi();
	const pending = api.hold<{ summaries: typeof summaries }>();
	api.on(ObservabilityService, {
		listTraces: async ({ params }) => (params!.traceIds.length > 0 ? await pending.response : { summaries }),
	});
	await renderTraces(api, "&traceCols=when,attr:tenant.id");
	await expect.element(traceRow()).toBeVisible();
	await expect.element(page.getByRole("columnheader", { name: "tenant.id", exact: true })).toBeVisible();
	await expect.element(traceRow()).not.toMatchTextContent("—");
	pending.release({ summaries: summaries.map((t) => ({ ...t, attributes: { "tenant.id": "acme" } })) });
	await expect.element(traceRow()).toMatchTextContent("acme");
});

test("a Live refresh reads attribute values only for traces new to the list", async () => {
	vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
	try {
		const { api, summaries } = traceApi();
		let listed = summaries;
		api.on(ObservabilityService, {
			listTraces: ({ params }) => {
				if (params!.traceIds.length === 0) return { summaries: listed };
				const rows = listed.filter((t) => params!.traceIds.includes(t.traceId));
				return { summaries: rows.map((t) => ({ ...t, attributes: { "tenant.id": `tenant-${t.traceId.slice(-4)}` } })) };
			},
		});
		await renderTraces(api, "&live=1&traceCols=when,attr:tenant.id");
		await expect.element(traceRow()).toMatchTextContent(`tenant-${summaries[0]!.traceId.slice(-4)}`);
		const reads = columnReads(api).length;
		await vi.advanceTimersByTimeAsync(5000);
		await vi.advanceTimersByTimeAsync(5000);
		await expect.element(traceRow()).toMatchTextContent(`tenant-${summaries[0]!.traceId.slice(-4)}`);
		expect(columnReads(api)).toHaveLength(reads);

		const arrived = { ...summaries[1]!, traceId: "e".repeat(32), rootSpanName: "Arrived during Live" };
		listed = [arrived, ...summaries];
		await vi.advanceTimersByTimeAsync(5000);
		await expect
			.element(page.getByRole("row", { name: "Open trace Arrived during Live", exact: true }))
			.toMatchTextContent("tenant-eeee");
		expect(columnReads(api).at(-1)?.params?.traceIds).toEqual([arrived.traceId]);
		await expect.element(traceRow()).toMatchTextContent(`tenant-${summaries[0]!.traceId.slice(-4)}`);
	} finally {
		vi.useRealTimers();
	}
});

test("switching the environment drops attribute values read in the old one", async () => {
	const { api, summaries } = traceApi();
	api.on(ObservabilityService, {
		listTraces: ({ scope, params }) => {
			if (params!.traceIds.length === 0) return { summaries };
			const tenant = scope!.environmentId === "env-staging" ? "staging-tenant" : "production-tenant";
			return { summaries: summaries.map((t) => ({ ...t, attributes: { "tenant.id": tenant } })) };
		},
	});
	await renderTraces(api, "&env=production&traceCols=when,attr:tenant.id");
	await expect.element(traceRow()).toMatchTextContent("production-tenant");
	const url = new URL(location.href);
	url.searchParams.set("env", "staging");
	history.pushState(null, "", url);
	window.dispatchEvent(new PopStateEvent("popstate"));
	await expect.element(traceRow()).toMatchTextContent("staging-tenant");
	expect(columnReads(api).at(-1)?.scope?.environmentId).toBe("env-staging");
});

test("the filter box suggests the attributes the column picker finds", async () => {
	const { api, summaries } = traceApi();
	api.on(ObservabilityService, {
		listTraces: ({ params }) => ({
			summaries: summaries.map((summary) => ({
				...summary,
				availableAttributeKeys: params!.includeAttributeKeys ? ["http.request.method", "tenant.id"] : [],
				attributes: {},
			})),
		}),
	});
	await renderTraces(api);
	await expect.element(traceRow()).toBeVisible();
	const filter = page.getByRole("combobox", { name: "Search and filter" });
	await filter.click();
	await expect.element(page.getByRole("option", { name: /^tenant\.id/ })).toBeVisible();
	await filter.fill("http.req");
	await expect.element(page.getByRole("option", { name: /^http\.request\.method/ })).toBeVisible();
	await expect.element(page.getByRole("option", { name: /^tenant\.id/ })).not.toBeInTheDocument();
	await page.getByRole("option", { name: /^http\.request\.method/ }).click();
	await expect.element(filter).toHaveValue("http.request.method:");
	await filter.fill("HTTP.REQ");
	await expect.element(page.getByRole("option", { name: /^http\.request\.method/ })).toBeVisible();
	await filter.fill("-");
	await expect.element(page.getByRole("option", { name: /^-tenant\.id/ })).toBeVisible();
});
