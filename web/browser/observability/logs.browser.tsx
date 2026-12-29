import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { createConnectQueryKey } from "@connectrpc/connect-query";
import {
	LogEntrySchema,
	LogLevel,
	ObservabilityService,
	type LogEntry,
} from "@gen/loco/observability/v1/observability_pb";
import { Code, ConnectError } from "@connectrpc/connect";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";
import { renderTraces, traceApi } from "./trace-fixture";

const entries = [
	create(LogEntrySchema, {
		timestamp: timestampFromMs(Date.now() - 1000),
		level: LogLevel.INFO,
		body: "A log before pausing",
		resourceId: "res-1",
	}),
];
const bucket = { startTime: timestampFromMs(Date.now() - 60_000), level: LogLevel.INFO, count: 1n };
function logsApi() {
	return traceApi().api.on(ObservabilityService, {
		queryLogs: () => ({ entries }),
		queryLogBuckets: () => ({ buckets: [bucket] }),
		async *tailLogs() {},
	});
}
async function renderLogs(api = logsApi(), query = "&view=logs&live=0") {
	await page.viewport(1280, 900);
	return await renderTraces(api, query);
}
const query = (router: Awaited<ReturnType<typeof renderLogs>>["router"]) =>
	new URLSearchParams(router.state.location.search);

for (const pending of [false, true])
	test(`an empty first batch keeps controls while volume ${pending ? "is loading" : "has data"}`, async () => {
		const api = logsApi().on(ObservabilityService, { queryLogs: () => ({ entries: [] }) });
		const held = api.hold<{ buckets: [] }>();
		if (pending) api.on(ObservabilityService, { queryLogBuckets: async () => await held.response });
		const result = await renderLogs(api);
		await expect.poll(() => api.requests(ObservabilityService, "queryLogBuckets").length).toBeGreaterThan(0);
		const logKey = createConnectQueryKey({ schema: ObservabilityService.method.queryLogs, cardinality: "finite" });
		await expect.poll(() => result.queryClient.isFetching({ queryKey: logKey })).toBe(0);
		await expect
			.element(page.getByRole("region", { name: "Log lines", exact: true }))
			.toHaveAttribute("aria-busy", "false");
		await expect.element(page.getByRole("combobox", { name: "Search and filter" })).toBeVisible();
		const info = page.getByRole("group", { name: "Log levels" }).getByRole("button", { name: /^Info/ });
		await expect.element(info).toMatchTextContent(pending ? "—" : "1");
	});

test("a live tail that fails after delivering lines shows the banner above them, and Retry keeps the banner and the lines until it connects", async () => {
	const api = logsApi();
	const reconnect = api.hold<never>();
	let streams = 0;
	api.on(ObservabilityService, {
		queryLogs: () => ({ entries: [] }),
		async *tailLogs() {
			streams += 1;
			if (streams === 1) {
				yield await Promise.resolve({
					entries: [
						create(LogEntrySchema, {
							timestamp: timestampFromMs(Date.now()),
							level: LogLevel.INFO,
							body: "Streamed before the failure",
							resourceId: "res-1",
						}),
					],
					cursor: "c1",
				});
				throw new ConnectError("no longer allowed", Code.PermissionDenied);
			}
			if (streams === 2) await reconnect.response;
			await new Promise(() => undefined);
		},
	});
	await renderLogs(api, "&view=logs");
	const line = page.getByText("Streamed before the failure", { exact: true });
	const banner = page.getByRole("alert").filter({ hasText: "Couldn’t load logs" });
	await expect.element(line).toBeVisible();
	await expect.element(banner).toBeVisible();
	await expect.element(banner).not.toMatchTextContent("no longer allowed");
	await banner.getByRole("button", { name: "Retry", exact: true }).click();
	await expect.poll(() => streams).toBe(2);
	await expect.element(banner.getByRole("button", { name: /Retrying$/ })).toHaveAttribute("aria-busy", "true");
	// The second connection fails after a while; the tail retries and the banner stays up throughout.
	await new Promise((resolve) => setTimeout(resolve, 2000));
	await expect.element(banner.getByRole("button", { name: /Retrying$/ })).toHaveAttribute("aria-busy", "true");
	reconnect.fail(new ConnectError("unavailable", Code.Unavailable));
	await expect.poll(() => streams, { timeout: 5000 }).toBe(3);
	await expect.element(banner).not.toBeInTheDocument();
	await expect.element(line).toBeVisible();
	expect(page.getByText("Streamed before the failure", { exact: true }).elements()).toHaveLength(1);
	const cursors = api.requests(ObservabilityService, "tailLogs").map((request) => request.params?.cursor);
	expect(cursors).toEqual(["", "c1", "c1", "c1"].slice(0, cursors.length));
});

test("Live/Pause keeps focus and volume while pending, suppresses duplicate starts and resumes a fixed window", async () => {
	const api = logsApi();
	const held = api.hold<{ entries: LogEntry[] }>();
	const buckets = api.hold<{ buckets: [] }>();
	let hold = false;
	api.on(ObservabilityService, {
		queryLogs: async () => (hold ? await held.response : { entries }),
		queryLogBuckets: async () => {
			if (hold) return await buckets.response;
			return { buckets: [{ ...bucket, count: 10005n }] };
		},
	});
	const result = await renderLogs(api, "&view=logs");
	await expect.element(page.getByText("A log before pausing", { exact: true })).toBeVisible();
	const range = () => page.elementLocator(document.querySelector("[data-time-range-picker]")!);
	await expect.poll(() => document.querySelector("[data-time-range-picker]")).not.toBeNull();
	await range().click();
	const live = () => page.getByRole("button", { name: /^(Live|Pause|Starting…)$/ });
	await expect.element(live()).toHaveAttribute("aria-pressed", "true");
	expect(query(result.router).has("live")).toBe(false);
	live().element().focus();
	await userEvent.keyboard("{Enter}");
	await expect.element(live()).toHaveAttribute("aria-pressed", "false");
	await expect.poll(() => query(result.router).get("live")).toBe("0");
	await userEvent.keyboard("{Escape}");
	await result.unmount();
	const paused = await renderLogs(api, "&view=logs&live=0");
	await expect.poll(() => document.querySelector("[data-time-range-picker]")).not.toBeNull();
	await range().click();
	await expect.element(live()).toHaveAttribute("aria-pressed", "false");
	const volume = page.getByRole("slider", { name: /^Log volume/ });
	await expect.element(volume).toBeVisible();
	hold = true;
	const before = api.requests(ObservabilityService, "queryLogs").length;
	live().element().focus();
	await userEvent.keyboard("{Enter}");
	await expect.element(live()).toHaveTextContent("Starting…");
	await expect.element(live()).toHaveAttribute("aria-busy", "true");
	await userEvent.keyboard("{Enter}");
	await expect.element(live()).toHaveFocus();
	expect(api.requests(ObservabilityService, "queryLogs")).toHaveLength(before + 1);
	hold = false;
	held.release({ entries: [] });
	await expect.element(live()).toHaveAttribute("aria-pressed", "true");
	await expect.element(live()).toHaveFocus();
	await expect.poll(() => document.querySelector('[data-slot="volume-bars"]')).not.toBeNull();
	await expect.element(volume).toBeVisible();
	buckets.release({ buckets: [] });
	await expect.poll(() => paused.queryClient.isFetching()).toBe(0);
	await expect.element(volume).toBeVisible();
	await expect.poll(() => query(paused.router).has("live")).toBe(false);
	await userEvent.keyboard("{Enter}");
	await expect.element(live()).toHaveAttribute("aria-pressed", "false");
	await paused.unmount();
	const end = Date.now() - 3_600_000;
	const fixed = await renderLogs(logsApi(), `&view=logs&from=${end - 3_600_000}&to=${end}`);
	await expect.poll(() => document.querySelector("[data-time-range-picker]")).not.toBeNull();
	await range().click();
	await expect.element(live()).toHaveAttribute("aria-pressed", "false");
	await live().click();
	await expect.poll(() => query(fixed.router).has("from") || query(fixed.router).has("to")).toBe(false);
	await expect.element(live()).toHaveAttribute("aria-pressed", "true");
});

test("a first visit with no logs or volume keeps the first-run guidance", async () => {
	const api = logsApi().on(ObservabilityService, {
		queryLogs: () => ({ entries: [] }),
		queryLogBuckets: () => ({ buckets: [] }),
	});
	await renderLogs(api);
	await expect.element(page.getByText("No logs in the past 15 minutes", { exact: true })).toBeVisible();
});

test("switching from a scope with logs to an empty time range restores first-run guidance", async () => {
	const timestamp = timestampFromMs(Date.now() - 600_000);
	const entry = create(LogEntrySchema, {
		timestamp,
		level: LogLevel.INFO,
		body: "A log from ten minutes ago",
		resourceId: "res-1",
	});
	const api = logsApi().on(ObservabilityService, {
		queryLogs: (req) => ({ entries: req.params!.startTime!.seconds <= timestamp.seconds ? [entry] : [] }),
		queryLogBuckets: (req) => ({
			buckets: req.params!.startTime!.seconds <= timestamp.seconds ? [{ ...bucket, startTime: timestamp }] : [],
		}),
	});
	const { router } = await renderLogs(api);
	await expect.element(page.getByText(entry.body, { exact: true })).toBeVisible();
	await router.navigate({ search: "?view=logs&live=0&range=5m" });
	await expect.element(page.getByText("No logs in the past 5 minutes", { exact: true })).toBeVisible();
});
