import { create, toBinary } from "@bufbuild/protobuf";
import { timestampFromDate } from "@bufbuild/protobuf/wkt";
import { BadRequestSchema, ErrorInfoSchema } from "@gen/google/rpc/error_details_pb";
import { Code, ConnectError } from "@connectrpc/connect";
import { ObservabilityService, TraceOrder } from "@gen/loco/observability/v1/observability_pb";
import { cleanup } from "vitest-browser-react";
import { expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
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
	expect(api.requests(ObservabilityService, "listTraces")[0]).toMatchObject({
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
	expect(new URLSearchParams(router.state.location.search).getAll("env").at(-1)).toBe("staging");
	for (const method of ["getTrace", "listTraces", "queryTraceBuckets"] as const) {
		const requests = api.requests(ObservabilityService, method);
		expect(requests.length).toBeGreaterThan(0);
		for (const request of requests) expect(request.scope?.environmentId).toBe("env-staging");
	}
	expect(api.requests(ObservabilityService, "queryLogs")[0]?.environmentId).toBe("env-staging");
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
			const rows = req.query.includes("@status:error") ? all.slice(0, 1) : all;
			const offset = Number(req.pageToken);
			return {
				summaries: rows.slice(offset, offset + req.pageSize),
				nextPageToken: offset + req.pageSize < rows.length ? String(offset + req.pageSize) : "",
			};
		},
		queryTraceBuckets: (req) => ({
			total: { traceCount: req.query.includes("@status:error") ? 1n : 67n, errorCount: 1n },
		}),
	});
	const { router } = await renderTraces(api);
	await expect.element(page.getByText("1–25 of 67", { exact: true })).toBeVisible();
	await expect.element(page.getByRole("row", { name: /^Open trace / })).toHaveLength(25);
	const first = api.requests(ObservabilityService, "listTraces")[0]!;
	await page.getByRole("button", { name: "Next page", exact: true }).click();
	await expect.element(page.getByText("26–50 of 67", { exact: true })).toBeVisible();
	expect(api.requests(ObservabilityService, "listTraces").at(-1)?.pageToken).toBe("25");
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
			.poll(() => api.requests(ObservabilityService, "listTraces").at(-1))
			.toMatchObject({
				pageToken: "",
				orderBy: order,
				descending: true,
				startTime: first.startTime,
				endTime: first.endTime,
			});
		await page.getByRole("button", { name: label, exact: true }).click();
		await expect.poll(() => api.requests(ObservabilityService, "listTraces").at(-1)?.descending).toBe(false);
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
	await expect.poll(() => api.requests(ObservabilityService, "listTraces").at(-1)?.query).toBe("@status:error");
	await expect.element(page.getByRole("button", { name: /^All\s*67$/ })).toBeVisible();
	expect(api.requests(ObservabilityService, "queryTraceBuckets")).toHaveLength(buckets + 1);
	expect(api.requests(ObservabilityService, "queryTraceBuckets").at(-1)?.query).toBe("@status:error");
	expect(api.requests(ObservabilityService, "listTraces")).toHaveLength(reads + 1);
	await expect.element(page.getByText("1–1 of 1", { exact: true })).toBeVisible();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("q")).toBe("@status:error");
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
			if (req.pageToken === "stale") throw new ConnectError("invalid page_token", Code.InvalidArgument);
			return { summaries };
		},
	});
	const { router } = await renderTraces(api, "&page=stale");
	await expect.element(traceRow()).toBeVisible();
	await expect.poll(() => router.state.location.search).not.toContain("stale");
	expect(api.requests(ObservabilityService, "listTraces").map((r) => r.pageToken)).toEqual(["stale", ""]);
	expect(flashedError).toBe(false);
	await expect
		.element(page.getByRole("heading", { name: "Couldn’t load traces", exact: true }))
		.not.toBeInTheDocument();
});

for (const query of ["products", "@duration:>100", "@trace:invalid"]) {
	test(`submits query ${query} without rewriting it`, async () => {
		const { api } = traceApi();
		await renderTraces(api, `&q=${encodeURIComponent(query)}`);
		await expect.element(traceRow()).toBeVisible();
		if (query === "@duration:>100")
			await expect.element(page.getByRole("button", { name: "Remove duration >100", exact: true })).toBeVisible();
		expect(api.requests(ObservabilityService, "listTraces").at(-1)?.query).toBe(query);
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
		const hint = page.getByText("@duration:>500", { exact: true });
		await expect.element(hint).toBeVisible();
		await expect
			.element(page.elementLocator(hint.element().parentElement!))
			.toMatchTextContent(/@duration:>500\s*compare/);
		await expect.element(page.getByRole("button", { name: "Pin this search" })).not.toBeInTheDocument();
		await search().fill("");
		await userEvent.keyboard("{Escape}");
		await expect.element(page.getByRole("button", { name: "Pin this search" })).not.toBeInTheDocument();
	} finally {
		vi.useRealTimers();
	}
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
		.poll(() => api.requests(ObservabilityService, "listTraces").at(-1)?.startTime)
		.not.toEqual(first.startTime);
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
	await expect.element(retrying).toBeDisabled();
	await expect.element(retrying.getByRole("status", { name: "Loading" })).toBeVisible();
	await expect.element(error).toMatchTextContent("Couldn’t load traces");
	await expect.element(page.getByRole("region", { name: "Trace list", exact: true })).not.toBeInTheDocument();
	failedRetry.fail(new ConnectError("Invalid request.", Code.InvalidArgument));
	await expect.element(retry).toBeEnabled();
	await retry.click();
	await expect.poll(() => reads).toBe(3);
	await expect.element(retrying).toBeDisabled();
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
			if (req.query === "(((") throw error;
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
	await expect.poll(() => api.requests(ObservabilityService, "listTraces").at(-1)?.query).toBe("checkout");
	await expect.element(page.getByRole("alert")).not.toBeInTheDocument();
	corrected.release({ summaries });
	await expect.element(traceRow()).toBeVisible();
});

test("histogram readouts, brushing and reset change time bounds without adding a duration filter", async () => {
	const { api } = traceApi();
	api.on(ObservabilityService, {
		queryTraceBuckets: (req) => {
			const first = Number(req.startTime!.seconds);
			const last = Number(req.endTime!.seconds);
			const width = req.intervalSeconds;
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
	const lastIndex = Math.floor(Number(request.endTime!.seconds - request.startTime!.seconds) / request.intervalSeconds);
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
	expect(api.requests(ObservabilityService, "queryTraceBuckets").at(-1)?.query).not.toContain("@duration");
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
			expect(row.textContent).toMatch(/(OK|Error)\d/);
		}
	} finally {
		vi.useRealTimers();
	}
});

test("recent searches stay in their view, discard a quickly cleared query, and clear all persisted entries", async () => {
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
		await page.getByRole("button", { name: "Clear recent searches", exact: true }).click();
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
			return Number(request.endTime!.seconds - request.startTime!.seconds);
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
	expect(api.requests(ObservabilityService, "listTraces").at(-1)?.query).toBe("checkout");
});

test("an unknown resource link is sent to the API without dropping its name", async () => {
	const { api } = traceApi();
	await renderTraces(api, "&r=not-a-resource");
	await expect.element(traceRow()).toBeVisible();
	expect(api.requests(ObservabilityService, "listTraces").at(-1)?.query).toBe("@resource:not-a-resource");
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

test("trace columns accept arbitrary root attributes and retain selection in the URL", async () => {
	const { api, summaries } = traceApi();
	api.on(ObservabilityService, {
		listTraces: (request) => ({
			summaries: summaries.map((summary) => ({
				availableAttributeKeys: request.includeAttributeKeys
					? ["tenant.id", "http.request.method", "http.response.status_code", "db.system", "Duration"]
					: [],
				...summary,
				attributes: request.attributeKeys.includes("tenant.id") ? { "tenant.id": "acme" } : {},
			})),
		}),
	});
	const { router } = await renderTraces(api);
	await expect.element(traceRow()).toBeVisible();
	const picker = page.getByRole("button", { name: "Add a column", exact: true });
	await picker.click();
	await page.getByRole("combobox", { name: "Search columns", exact: true }).fill("http.");
	await expect.element(page.getByRole("group", { name: "HTTP", exact: true })).toBeVisible();
	await expect.element(page.getByRole("group", { name: "Database", exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByRole("option", { name: "http.request.method", exact: true })).toBeVisible();
	await expect.element(page.getByRole("option", { name: "http.response.status_code", exact: true })).toBeVisible();
	await expect.element(page.getByRole("option", { name: "Duration", exact: true })).not.toBeInTheDocument();
	expect(api.requests(ObservabilityService, "listTraces").at(-1)?.includeAttributeKeys).toBe(true);
	await userEvent.keyboard("{ArrowDown}{Enter}");
	await expect
		.element(page.getByRole("columnheader", { name: "http.response.status_code", exact: true }))
		.toBeVisible();
	expect(api.requests(ObservabilityService, "listTraces").at(-1)?.attributeKeys).toContain("http.response.status_code");
	await page.getByRole("option", { name: "http.response.status_code", exact: true }).click();
	await expect
		.element(page.getByRole("columnheader", { name: "http.response.status_code", exact: true }))
		.not.toBeInTheDocument();

	await page.getByRole("combobox", { name: "Search columns", exact: true }).fill("");
	await page.getByRole("option", { name: "Duration", exact: true }).click();
	await expect.element(page.getByRole("columnheader", { name: "Duration", exact: true })).not.toBeInTheDocument();
	const requestsBeforeInvalid = api.requests(ObservabilityService, "listTraces").length;
	await page.getByRole("combobox", { name: "Search columns", exact: true }).fill("界".repeat(100));
	await expect.element(page.getByRole("alert")).toMatchTextContent("Attribute keys must be 256 bytes or fewer.");
	await expect.element(page.getByRole("option", { name: /^Add attribute “界/ })).toBeDisabled();
	expect(api.requests(ObservabilityService, "listTraces")).toHaveLength(requestsBeforeInvalid);
	await page.getByRole("combobox", { name: "Search columns", exact: true }).fill("tenant.id");
	await expect
		.element(page.getByText("Attribute keys must be 256 bytes or fewer.", { exact: true }))
		.not.toBeInTheDocument();
	await userEvent.keyboard("{Enter}");
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByRole("columnheader", { name: "tenant.id", exact: true })).toBeVisible();
	await expect.element(traceRow()).toMatchTextContent("acme");
	await expect.poll(() => api.requests(ObservabilityService, "listTraces").at(-1)?.includeAttributeKeys).toBe(false);
	expect(api.requests(ObservabilityService, "listTraces").at(-1)?.scope?.traceIds).toEqual(
		summaries.map((summary) => summary.traceId).toSorted(),
	);
	const table = page.getByRole("table", { name: "Traces", exact: true });
	const from = table.getByRole("columnheader", { name: "tenant.id", exact: true }).element();
	const to = table.getByRole("columnheader", { name: "Resource", exact: true }).element();
	const transfer = new DataTransfer();
	for (const [node, type] of [
		[from, "dragstart"],
		[to, "dragover"],
		[to, "drop"],
		[from, "dragend"],
	] as const)
		node.dispatchEvent(new DragEvent(type, { dataTransfer: transfer, bubbles: true }));
	await expect
		.poll(() =>
			table
				.getByRole("columnheader")
				.elements()
				.map((node) => node.getAttribute("aria-label"))
				.indexOf("tenant.id"),
		)
		.toBe(1);

	expect(api.requests(ObservabilityService, "listTraces").at(-1)?.attributeKeys).toEqual(["tenant.id"]);
	expect(new URLSearchParams(router.state.location.search).get("traceCols")).toContain("attr:tenant.id");
	await picker.click();
	await page.getByRole("option", { name: "tenant.id", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByRole("columnheader", { name: "tenant.id", exact: true })).not.toBeInTheDocument();
	await picker.click();
	await page.getByRole("combobox", { name: "Search columns", exact: true }).fill("Duration");
	await expect
		.element(page.getByRole("option", { name: "Add attribute “Duration”", exact: true }))
		.not.toBeInTheDocument();
	await page.getByRole("option", { name: "Duration (attribute)", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	expect(api.requests(ObservabilityService, "listTraces").at(-1)?.attributeKeys).toEqual(["Duration"]);
	await expect.element(page.getByRole("columnheader", { name: "Duration (attribute)", exact: true })).toHaveLength(1);
});

test("freeform attributes keep case-sensitive identity and distinguish standard column labels", async () => {
	const { api } = traceApi();
	await renderTraces(api);
	await expect.element(traceRow()).toBeVisible();
	const picker = page.getByRole("button", { name: "Add a column", exact: true });
	await picker.click();
	const columnSearch = page.getByRole("combobox", { name: "Search columns", exact: true });
	for (const key of ["duration", "tenant.id", "Tenant.ID"]) {
		await columnSearch.fill(key);
		await page.getByRole("option", { name: `Add attribute “${key}”`, exact: true }).click();
		await columnSearch.fill(key);
		await expect
			.element(page.getByRole("option", { name: `Add attribute “${key}”`, exact: true }))
			.not.toBeInTheDocument();
	}
	await userEvent.keyboard("{Escape}");
	expect(api.requests(ObservabilityService, "listTraces").at(-1)?.attributeKeys).toEqual([
		"duration",
		"tenant.id",
		"Tenant.ID",
	]);
	for (const label of ["Duration", "duration (attribute)", "tenant.id", "Tenant.ID"]) {
		await expect.element(page.getByRole("columnheader", { name: label, exact: true })).toHaveLength(1);
	}
});

test("column metadata keeps visible trace rows and typing stable when late traces arrive", async () => {
	const { api, summaries } = traceApi();
	const pending = api.hold<{ summaries: typeof summaries }>();
	api.on(ObservabilityService, {
		listTraces: async (request) => {
			if (request.scope?.traceIds.length) return await pending.response;
			return { summaries };
		},
	});
	const { router } = await renderTraces(api);
	await expect.element(traceRow()).toBeVisible();
	const rows = () =>
		page
			.getByRole("table", { name: "Traces", exact: true })
			.getByRole("row", { name: /^Open trace / })
			.elements()
			.map((node) => node.getAttribute("aria-label"));
	const before = rows();
	await page.getByRole("button", { name: "Add a column", exact: true }).click();
	const columnSearch = page.getByRole("combobox", { name: "Search columns", exact: true });
	await columnSearch.click();
	await userEvent.keyboard("ht");
	const metadataRequest = api.requests(ObservabilityService, "listTraces").at(-1)!;
	expect(metadataRequest.scope?.traceIds.toSorted()).toEqual(summaries.map((t) => t.traceId).toSorted());
	const unrelated = { ...summaries[0]!, traceId: "9".repeat(32), rootSpanName: "Late newer trace" };
	pending.release({
		summaries: [
			unrelated,
			...summaries.map((t) => ({
				...t,
				availableAttributeKeys: ["http.route"],
				attributes: { "http.route": "/checkout" },
			})),
		],
	});
	await expect.element(page.getByRole("option", { name: "http.route", exact: true })).toBeVisible();
	await expect.element(columnSearch).toHaveValue("ht");
	await userEvent.keyboard("tp.");
	await expect.element(columnSearch).toHaveValue("http.");
	expect(rows()).toEqual(before);
	expect(api.requests(ObservabilityService, "listTraces").filter((r) => !r.scope?.traceIds.length)).toHaveLength(1);
	await page.getByRole("option", { name: "http.route", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	expect(rows()).toEqual(before);
	await expect.element(page.getByRole("columnheader", { name: "http.route", exact: true })).toHaveLength(1);
	expect(new URLSearchParams(router.state.location.search).get("page")).toBeNull();
});

test("Live advances trace reads and Pause holds the current window", async () => {
	vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
	try {
		const { api } = traceApi();
		const { router } = await renderTraces(api);
		await expect.element(traceRow()).toBeVisible();
		const last = () => api.requests(ObservabilityService, "listTraces").findLast((r) => !r.scope?.traceIds.length)!;
		const end = (r: ReturnType<typeof last>) => Number(r.endTime!.seconds) * 1000 + r.endTime!.nanos / 1000000;
		await page.getByRole("button", { name: /Past 15 minutes/ }).click();
		await page.getByRole("button", { name: "Live", exact: true }).click();
		await expect.poll(() => new URLSearchParams(router.state.location.search).get("live")).toBe("1");
		await userEvent.keyboard("{Escape}");
		await expect.element(page.getByRole("button", { name: "Pause", exact: true })).not.toBeInTheDocument();
		const before = end(last());
		await vi.advanceTimersByTimeAsync(5000);
		await expect.poll(() => end(last())).toBeGreaterThan(before);
		await page.getByRole("button", { name: /Past 15 minutes/ }).click();
		await page.getByRole("button", { name: "Pause", exact: true }).click();
		await expect.poll(() => new URLSearchParams(router.state.location.search).get("live")).toBeNull();
		await userEvent.keyboard("{Escape}");
		const paused = end(last());
		await vi.advanceTimersByTimeAsync(10000);
		expect(end(last())).toBe(paused);
	} finally {
		vi.useRealTimers();
	}
});

test("trace columns from the URL drop attribute keys the API rejects", async () => {
	const { api } = traceApi();
	const long = `attr:${"k".repeat(257)}`;
	const extra = Array.from({ length: 33 }, (_, i) => `attr:key${String(i)}`).join(",");
	await renderTraces(api, `&traceCols=when,attr:,${long},${extra}`);
	await expect.element(traceRow()).toBeVisible();
	await expect
		.poll(() => api.requests(ObservabilityService, "listTraces").at(-1)?.attributeKeys)
		.toEqual(Array.from({ length: 32 }, (_, i) => `key${String(i)}`));
});

test("an attribute column named after an object property shows a dash when absent", async () => {
	const { api } = traceApi();
	await renderTraces(api, "&traceCols=when,attr:constructor");
	await expect.element(page.getByRole("columnheader", { name: "constructor", exact: true })).toBeVisible();
	await expect.element(traceRow()).toMatchTextContent("—");
	await expect.element(traceRow()).not.toMatchTextContent(/function/);
});

test("a failed attribute read is shown beside the table", async () => {
	const { api, summaries } = traceApi();
	api.on(ObservabilityService, {
		listTraces: (request) => {
			if (request.scope?.traceIds.length) throw new ConnectError("attribute read failed", Code.Unavailable);
			return { summaries };
		},
	});
	await renderTraces(api, "&traceCols=when,attr:tenant.id");
	await expect.element(page.getByRole("alert")).toMatchTextContent("Attribute read failed.");
});

test("Live keeps attribute values of the same traces without reading them again", async () => {
	vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
	try {
		const { api, summaries } = traceApi();
		api.on(ObservabilityService, {
			listTraces: (request) => ({
				summaries: summaries.map((summary) => ({
					...summary,
					attributes: request.attributeKeys.includes("tenant.id") ? { "tenant.id": "acme" } : {},
				})),
			}),
		});
		await renderTraces(api, "&traceCols=when,resource,attr:tenant.id");
		await expect.element(traceRow()).toMatchTextContent("acme");
		const metadataReads = () =>
			api.requests(ObservabilityService, "listTraces").filter((r) => r.scope?.traceIds.length);
		const primaryReads = () => api.requests(ObservabilityService, "listTraces").length - metadataReads().length;
		await page.getByRole("button", { name: /Past 15 minutes/ }).click();
		await page.getByRole("button", { name: "Live", exact: true }).click();
		await userEvent.keyboard("{Escape}");
		const reads = metadataReads().length;
		const primary = primaryReads();
		await vi.advanceTimersByTimeAsync(5000);
		await expect.poll(primaryReads).toBeGreaterThan(primary);
		await expect.element(traceRow()).toMatchTextContent("acme");
		expect(metadataReads()).toHaveLength(reads);
	} finally {
		vi.useRealTimers();
	}
});

test("attribute autocomplete waits for nearby keys before offering a new column", async () => {
	const { api, summaries } = traceApi();
	const keys = api.hold<{ summaries: typeof summaries }>();
	api.on(ObservabilityService, {
		listTraces: async (request) => (request.includeAttributeKeys ? await keys.response : { summaries }),
	});
	await renderTraces(api);
	await expect.element(traceRow()).toBeVisible();
	await page.getByRole("button", { name: "Add a column", exact: true }).click();
	await page.getByRole("combobox", { name: "Search columns", exact: true }).fill("http.");
	await expect.element(page.getByRole("status").filter({ hasText: "Loading columns…" })).toBeVisible();
	await expect.element(page.getByRole("option", { name: /^Add / })).not.toBeInTheDocument();
	await userEvent.keyboard("{Enter}");
	expect(api.requests(ObservabilityService, "listTraces").at(-1)?.attributeKeys).toEqual([]);
	keys.release({
		summaries: summaries.map((summary) => ({ ...summary, availableAttributeKeys: ["http.request.method"] })),
	});
	await expect.element(page.getByRole("option", { name: "http.request.method", exact: true })).toBeVisible();
	await userEvent.keyboard("{Enter}");
	await expect.element(page.getByRole("columnheader", { name: "http.request.method", exact: true })).toBeVisible();
});
