import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import {
	LogEntrySchema,
	LogLevel,
	ObservabilityService,
	type LogEntry,
} from "@gen/loco/observability/v1/observability_pb";
import { expect, onTestFinished, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";
import { controlsApi, entries, pilot, renderControls, stamp } from "./controls-fixture";

const lines = () => page.getByRole("region", { name: "Log lines", exact: true });
const detail = () => page.getByRole("dialog");
const search = () => page.getByRole("combobox", { name: "Search and filter" });
const query = (router: Awaited<ReturnType<typeof renderControls>>["router"]) =>
	new URLSearchParams(router.state.location.search);

function withLogs(logs: LogEntry[]) {
	return controlsApi().on(ObservabilityService, { queryLogs: () => ({ entries: logs }) });
}

test("level counts and keyboard toggles update the applied query and the selected line's severity", async () => {
	const { router } = await renderControls(controlsApi(), "&view=logs&live=0&q=@level:warn");
	const levels = page.getByRole("group", { name: "Log levels" });
	const warn = levels.getByRole("button", { name: /^Warn/ });
	await expect.element(warn).toMatchTextContent("2");
	await lines().getByRole("row").filter({ hasText: "Request completed (2)" }).click();
	await expect.element(detail()).toMatchTextContent("Warning");
	await userEvent.keyboard("{Escape}");
	await expect.element(warn).toHaveAttribute("aria-pressed", "true");
	const error = levels.getByRole("button", { name: /^Error/ });
	await error.click();
	await expect.element(error).toHaveAttribute("aria-pressed", "true");
	await expect.poll(() => query(router).get("q")).toBe("@level:warn @level:error");
	warn.element().focus();
	await userEvent.keyboard(" ");
	await expect.element(warn).toHaveAttribute("aria-pressed", "false");
	await expect.poll(() => query(router).get("q")).toBe("@level:error");
});

test("custom columns and 12-hour timestamps are readable, Time resizes, and empty filters differ from no collected logs", async () => {
	const logs = Array.from({ length: 3 }, (_, i) =>
		create(LogEntrySchema, {
			timestamp: stamp(i * 1000),
			level: LogLevel.WARN,
			body: "Slow request",
			resourceId: pilot.id,
			logAttributes: { "container.image.name": "registry.example/app:1" },
		}),
	);
	const result = await renderControls(withLogs(logs), "&view=logs&live=0&cols=level,resource,container.image.name");
	await expect.element(lines().getByRole("row").filter({ hasText: "Slow request" }).first()).toBeVisible();
	for (const name of ["Time", "Level", "Resource", "container.image.name"])
		await expect.element(lines().getByRole("columnheader", { name, exact: true })).toBeVisible();
	const clipped = [...lines().element().querySelectorAll<HTMLElement>("th span,td span")].filter(
		(node) =>
			node.scrollWidth > node.clientWidth + 1 &&
			node.querySelector(".truncate") === null &&
			/^(Time|Level|Warning|[\d:.]+|container\.image\.name)$/.test(node.textContent.trim()),
	);
	expect(clipped.map((node) => node.textContent)).toEqual([]);
	localStorage.setItem("loco-clock", "12");
	const shared = result.router.state.location.search;
	await result.unmount();
	const restored = await renderControls(withLogs(logs), shared);
	const time = () =>
		lines().getByRole("row").filter({ hasText: "Slow request" }).first().getByRole("cell").first().element();
	await expect.poll(() => time().querySelector("span")?.textContent).toMatch(/^\d+:\d\d:\d\d\.\d{3} [AP]M$/);
	expect(time().scrollWidth).toBeLessThanOrEqual(time().clientWidth);
	const before = time().clientWidth;
	page.getByRole("separator", { name: "Resize Time" }).element().focus();
	await userEvent.keyboard("{ArrowRight}");
	await expect.poll(() => query(restored.router).get("widths")).toMatch(/time:\d+/);
	await expect.poll(() => time().clientWidth).toBeGreaterThan(before);
	await restored.unmount();
	const filtered = await renderControls(withLogs([]), "&view=logs&live=0&q=no-such-line");
	await expect.element(page.getByText("No lines match these filters.", { exact: true })).toBeVisible();
	await filtered.unmount();
	await renderControls(withLogs([]).on(ObservabilityService, { queryLogBuckets: () => ({ buckets: [] }) }));
	await expect
		.element(page.getByText("Anything shared's resources write to stdout or stderr lands here.", { exact: true }))
		.toBeVisible();
});

test("workload logs keep Kubernetes identity out of resource filters and offer only applicable navigation", async () => {
	await renderControls(
		withLogs([
			create(LogEntrySchema, {
				timestamp: stamp(5000),
				level: LogLevel.INFO,
				body: "Checkout request served",
				resourceId: pilot.id,
				resourceAttributes: { "k8s.pod.name": "controls-pilot-7d9f-x2k4p" },
			}),
			create(LogEntrySchema, {
				timestamp: stamp(9000),
				level: LogLevel.ERROR,
				body: "Broker connection lost",
				resourceAttributes: { "k8s.statefulset.name": "kafka", "k8s.pod.name": "kafka-0" },
			}),
		]),
	);
	const row = lines().getByRole("row").filter({ hasText: "Broker connection lost" });
	await expect.element(row).toMatchTextContent("kafka");
	await expect.element(lines()).not.toMatchTextContent("unknown");
	await expect.element(row.getByTitle("Kubernetes workload, not a Loco resource")).toBeVisible();
	await search().fill("@resource:");
	await expect.element(page.getByRole("option", { name: /^@resource:controls-pilot/ })).toBeVisible();
	await expect.element(page.getByRole("option", { name: /kafka/ })).not.toBeInTheDocument();
	await userEvent.keyboard("{Escape}");
	await row.click();
	await expect.element(detail().getByTitle("Kubernetes workload, not a Loco resource")).toBeVisible();
	await expect.element(detail().getByText("@resource", { exact: true })).not.toBeInTheDocument();
	await expect.element(detail().getByText("@k8s.statefulset.name", { exact: true })).toBeVisible();
	await detail().getByRole("button", { name: "More for this line", exact: true }).click();
	await expect.element(page.getByRole("menuitem", { name: /^Logs around this line/ })).toBeVisible();
	await expect.element(page.getByRole("menuitem", { name: /^Metrics around/ })).not.toBeInTheDocument();
	await expect.element(page.getByRole("menuitem", { name: /^View / })).not.toBeInTheDocument();
	await userEvent.keyboard("{Escape}{Escape}");
	await expect.element(detail()).not.toBeInTheDocument();
	await lines().getByRole("row").filter({ hasText: "Checkout request served" }).click();
	await expect.element(detail().getByText("@resource", { exact: true })).toBeVisible();
	await detail().getByRole("button", { name: "More for this line", exact: true }).click();
	await expect.element(page.getByRole("menuitem", { name: /^Metrics around/ })).toBeVisible();
});

test("message templates resolve known attributes and retain their original template", async () => {
	const template = "GetCartAsync called with userId={userId} in {region}";
	await renderControls(
		withLogs([
			create(LogEntrySchema, {
				timestamp: stamp(5000),
				level: LogLevel.INFO,
				body: template,
				resourceId: pilot.id,
				logAttributes: { userId: "u-42" },
			}),
		]),
	);
	const rendered = "GetCartAsync called with userId=u-42 in {region}";
	await lines().getByRole("row").filter({ hasText: rendered }).click();
	await expect.element(detail().getByText(rendered, { exact: true })).toBeVisible();
	await expect.element(detail().getByText(template, { exact: true })).toBeVisible();
});

test("loaded-log paging restores page and detail, navigates adjacent lines, copies both forms and adds a column", async () => {
	const copy = vi.spyOn(navigator.clipboard, "writeText").mockResolvedValue();
	onTestFinished(() => {
		copy.mockRestore();
	});
	const logs = Array.from({ length: 120 }, (_, i) =>
		create(LogEntrySchema, {
			timestamp: stamp((i * 7 + 1) * 1000),
			level: LogLevel.INFO,
			body: `Paged line ${i + 1}`,
			resourceId: pilot.id,
			resourceAttributes: { "cloud.region": "us-ca-1" },
			logAttributes: { "http.request.method": "GET" },
		}),
	);
	const result = await renderControls(withLogs(logs), "&view=logs&live=0&size=25");
	const label = () => page.getByText(/of 120 loaded$/);
	await expect.element(label()).toHaveTextContent("1–25 of 120 loaded");
	await expect.element(page.getByRole("button", { name: "Newest", exact: true })).toBeDisabled();
	await page.getByRole("button", { name: "Oldest", exact: true }).click();
	await expect.element(label()).toHaveTextContent("101–120 of 120 loaded");
	await expect.poll(() => query(result.router).get("page")).toBe("last");
	await expect.element(page.getByRole("button", { name: "Oldest", exact: true })).toBeDisabled();
	await page.getByRole("button", { name: "Newest", exact: true }).click();
	await expect.element(label()).toHaveTextContent("1–25 of 120 loaded");
	await page.getByRole("button", { name: "Older", exact: true }).click();
	await expect.element(label()).toHaveTextContent("26–50 of 120 loaded");
	await page.getByRole("group", { name: "Rows per page" }).getByRole("button", { name: "250", exact: true }).click();
	await expect.element(label()).toHaveTextContent("1–120 of 120 loaded");
	await expect.poll(() => query(result.router).get("size")).toBe("250");
	await result.router.navigate(`${result.router.state.location.pathname}?view=logs&live=0&size=25&page=2`);
	await expect.element(label()).toHaveTextContent("26–50 of 120 loaded");
	await lines()
		.getByRole("row")
		.filter({ hasText: /Paged line 30\b/ })
		.click();
	await expect.poll(() => query(result.router).get("log")).not.toBeNull();
	const shared = result.router.state.location.search;
	await result.unmount();
	const restored = await renderControls(withLogs(logs), shared);
	await expect.element(detail()).toMatchTextContent("Paged line 30");
	await userEvent.keyboard("{ArrowDown}");
	await expect.element(detail()).toMatchTextContent("Paged line 31");
	await userEvent.keyboard("{ArrowUp}");
	await expect.element(detail()).toMatchTextContent("Paged line 30");
	await expect.element(detail()).toMatchTextContent("@resource");
	await detail().getByRole("button", { name: "More for this line", exact: true }).click();
	await expect.element(page.getByRole("menuitem", { name: /^View controls-pilot/ })).toBeVisible();
	await expect.element(page.getByRole("menuitem", { name: /^View trace/ })).not.toBeInTheDocument();
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByRole("menu")).not.toBeInTheDocument();
	await expect.element(detail()).toBeVisible();
	await userEvent.keyboard("{Escape}");
	await expect.element(detail()).not.toBeInTheDocument();
	await expect.poll(() => query(restored.router).has("log")).toBe(false);
	const row = lines()
		.getByRole("row")
		.filter({ hasText: /Paged line 30\b/ });
	for (const action of ["Copy message", "Copy as JSON"]) {
		await row.hover();
		await row.getByRole("button", { name: "Line actions", exact: true }).click();
		await page.getByRole("menuitem", { name: action, exact: true }).click();
		if (action === "Copy message") expect(copy).toHaveBeenLastCalledWith("Paged line 30");
		else {
			const value = JSON.parse(copy.mock.lastCall![0]) as Record<string, unknown>;
			expect(value["message"]).toBe("Paged line 30");
			expect(value["timestamp"]).toMatch(/(Z|[+-]\d\d:\d\d)$/);
			expect(value).not.toHaveProperty("trace_id");
			expect(value).not.toHaveProperty("span_id");
		}
	}
	await page.getByRole("button", { name: "Add a column", exact: true }).click();
	await page.getByRole("dialog", { name: "Columns" }).getByRole("checkbox", { name: "Method", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	await expect.poll(() => query(restored.router).get("cols")).toContain("method");
	await expect
		.element(
			lines()
				.getByRole("row")
				.filter({ hasText: /Paged line 30\b/ })
				.getByRole("cell", { name: "GET", exact: true }),
		)
		.toHaveLength(1);
	const header = page.getByRole("columnheader", { name: "Resource", exact: true });
	const before = header.element().getBoundingClientRect().width;
	page.getByRole("separator", { name: "Resize Resource" }).element().focus();
	await userEvent.keyboard("{ArrowRight}");
	await expect.poll(() => query(restored.router).get("widths")).toMatch(/resource:\d+/);
	await expect.poll(() => header.element().getBoundingClientRect().width).toBeCloseTo(before + 16, 0);
});

test("the capped summary separates loaded rows, range totals and Older loading", async () => {
	const api = withLogs(entries);
	api.on(ObservabilityService, {
		queryLogs: () => ({
			entries: Array.from({ length: 30 }, (_, i) =>
				create(LogEntrySchema, {
					timestamp: stamp(i * 7000),
					level: LogLevel.INFO,
					body: `Capped line ${i + 1}`,
					resourceId: pilot.id,
				}),
			),
			nextPageToken: "more",
		}),
	});
	await renderControls(api, "&view=logs&size=25");
	await expect
		.element(page.getByText(/^1–25 of 30\+ loaded/))
		.toMatchTextContent("10,014 lines in range, 1,000 per load, Older loads more");
});

test("choosing the active preset pauses live logs without dropping streamed rows and Refresh replaces them", async () => {
	const api = controlsApi();
	api.on(ObservabilityService, {
		async *tailLogs() {
			yield await Promise.resolve({
				event: {
					case: "entry" as const,
					value: create(LogEntrySchema, {
						timestamp: stamp(),
						level: LogLevel.INFO,
						body: "Streamed before picking the active preset",
						resourceId: pilot.id,
					}),
				},
			});
		},
	});
	const { router } = await renderControls(api, "&view=logs");
	const streamed = page.getByText("Streamed before picking the active preset", { exact: true });
	await expect.element(streamed).toBeVisible();
	await page.elementLocator(document.querySelector("[data-time-range-picker]")!).click();
	const picker = page.getByRole("dialog", { name: "Time range" });
	await page
		.elementLocator(picker.getByRole("group", { name: "Presets" }).element().querySelector('[aria-pressed="true"]')!)
		.click();
	await expect.element(picker).not.toBeInTheDocument();
	await expect.poll(() => query(router).get("live")).toBe("0");
	await expect
		.element(page.elementLocator(document.querySelector("[data-time-range-picker]")!))
		.not.toMatchTextContent("Live");
	await expect.element(streamed).toBeVisible();
	await page.getByRole("button", { name: "Refresh", exact: true }).click();
	await expect.element(streamed).not.toBeInTheDocument();
});

test("volume failure stays visible during a pending live poll and recovers without hiding log rows", async () => {
	vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
	try {
		const api = controlsApi();
		const held = api.hold<{ buckets: [] }>();
		let mode = "error";
		api.on(ObservabilityService, {
			queryLogBuckets: async () => {
				if (mode === "error") throw new ConnectError("boom", Code.Internal);
				if (mode === "held") return await held.response;
				return { buckets: [] };
			},
		});
		await renderControls(api, "&view=logs");
		await expect.element(page.getByText("Request completed (1)", { exact: true })).toBeVisible();
		const panel = page.getByRole("region", { name: "Log volume" });
		const failed = panel.getByRole("alert");
		await expect.element(failed).toMatchTextContent("Couldn’t load log volume");
		await expect
			.element(page.elementLocator(document.querySelector("[data-time-range-picker]")!))
			.toMatchTextContent("Live");
		mode = "held";
		const reads = api.requests(ObservabilityService, "queryLogBuckets").length;
		await vi.advanceTimersByTimeAsync(15_000);
		await expect.poll(() => api.requests(ObservabilityService, "queryLogBuckets").length).toBeGreaterThan(reads);
		await expect.element(failed).toBeVisible();
		await expect
			.element(page.elementLocator(document.querySelector("[data-time-range-picker]")!))
			.toMatchTextContent("Live");
		mode = "normal";
		held.release({ buckets: [] });
		await expect.element(panel.getByRole("slider", { name: /^Log volume/ })).toBeVisible();
		await expect.element(failed).not.toBeInTheDocument();
		await expect.element(page.getByText("Request completed (1)", { exact: true })).toBeVisible();
	} finally {
		vi.useRealTimers();
	}
});
