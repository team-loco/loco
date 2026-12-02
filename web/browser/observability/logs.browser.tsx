import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import {
	LogEntrySchema,
	LogLevel,
	ObservabilityService,
	type LogEntry,
} from "@gen/loco/observability/v1/observability_pb";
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
function logsApi() {
	return traceApi().api.on(ObservabilityService, {
		queryLogs: () => ({ entries }),
		queryLogBuckets: (req) => ({
			buckets: [{ startTime: req.endTime, level: LogLevel.INFO, count: 1n }],
		}),
		async *tailLogs() {},
	});
}
async function renderLogs(api = logsApi(), query = "&view=logs&live=0") {
	await page.viewport(1280, 900);
	return await renderTraces(api, query);
}
const query = (router: Awaited<ReturnType<typeof renderLogs>>["router"]) =>
	new URLSearchParams(router.state.location.search);

test("Live/Pause keeps focus and volume while pending, suppresses duplicate starts and resumes a fixed window", async () => {
	const api = logsApi();
	const held = api.hold<{ entries: LogEntry[] }>();
	const buckets = api.hold<{ buckets: [] }>();
	let hold = false;
	api.on(ObservabilityService, {
		queryLogs: async () => (hold ? await held.response : { entries }),
		queryLogBuckets: async (req) => {
			if (hold) return await buckets.response;
			const width = BigInt(req.intervalSeconds);
			return {
				buckets: [
					{
						startTime: { seconds: (req.endTime!.seconds / width) * width },
						level: LogLevel.INFO,
						count: 10005n,
					},
				],
			};
		},
	});
	const result = await renderLogs(api, "&view=logs");
	await expect.element(page.getByText("A log before pausing", { exact: true })).toBeVisible();
	const range = () => page.elementLocator(document.querySelector("[data-time-range-picker]")!);
	await expect.poll(() => document.querySelector("[data-time-range-picker]")).not.toBeNull();
	await range().click();
	const live = () => page.getByRole("button", { name: /^(Live|Pause|Starting…)$/ });
	await expect.element(live()).toHaveAttribute("aria-pressed", "true");
	await expect.element(live()).toHaveTextContent("Pause");
	expect(query(result.router).has("live")).toBe(false);
	live().element().focus();
	await userEvent.keyboard("{Enter}");
	await expect.element(live()).toHaveAttribute("aria-pressed", "false");
	await expect.element(live()).toHaveTextContent("Live");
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
	expect(document.querySelector('[data-slot="volume-bars"]'), document.body.innerText).not.toBeNull();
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
	await expect.element(live()).toBeEnabled();
	await expect.element(live()).toHaveAttribute("aria-pressed", "false");
	await live().click();
	await expect.poll(() => query(fixed.router).has("from") || query(fixed.router).has("to")).toBe(false);
	await expect.element(live()).toHaveAttribute("aria-pressed", "true");
	await expect.element(live()).toHaveTextContent("Pause");
});

test("a first visit with no logs or volume keeps the first-run guidance", async () => {
	const api = logsApi().on(ObservabilityService, {
		queryLogs: () => ({ entries: [] }),
		queryLogBuckets: () => ({ buckets: [] }),
	});
	await renderLogs(api);
	await expect.element(page.getByText("No logs in the past 15 minutes", { exact: true })).toBeVisible();
});
