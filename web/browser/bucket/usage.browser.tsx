import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import type { Timestamp } from "@bufbuild/protobuf/wkt";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { expect, test } from "vitest";
import { page, userEvent } from "vitest/browser";

import { BUCKET_METRICS } from "@/lib/bucket";
import { maybeTsMs } from "@/lib/time";

import { bucket, bucketApi, renderSections } from "./sections-fixture";

interface Readings {
	requests?: number;
	clientErrors?: number;
	serverErrors?: number;
	p50?: number;
	p95?: number;
	bytesOut?: number;
	bytesIn?: number;
}

/** The page of a time, three quarters of the way through whatever range is asked for. */
function readingTime(startTime: Timestamp | undefined, endTime: Timestamp | undefined, stepMs: number): number {
	const startMs = maybeTsMs(startTime)!;
	const steps = Math.round((maybeTsMs(endTime)! - startMs) / stepMs);
	return Math.ceil(startMs / stepMs) * stepMs + Math.round(steps * 0.75) * stepMs;
}

/** Serves one reading per outcome and one gateway bucket, three quarters of the way through whatever range is asked for; requests are the total rate and bytes are per step. */
function usageApi(values: Readings) {
	const api = bucketApi([], { objects: 0, sizeBytes: 0 });
	const { requests, clientErrors = 0, serverErrors = 0 } = values;
	const outcomes: [string, number][] =
		requests === undefined
			? []
			: [
					["2xx", requests - clientErrors - serverErrors],
					["4xx", clientErrors],
					["5xx", serverErrors],
				];
	api.on(ObservabilityService, {
		queryMetrics: (request) => {
			const params = request.params!;
			if (params.metricName !== BUCKET_METRICS.requests) return { series: [] };
			const time = readingTime(params.startTime, params.endTime, params.intervalSeconds * 1000);
			return {
				series: outcomes.map(([outcome, value]) => ({
					resourceId: bucket.id,
					labels: { [params.groupByAttribute]: outcome },
					points: [{ timestamp: timestampFromMs(time), value }],
				})),
			};
		},
		queryRequestMetrics: (request) => {
			const { p50, p95, bytesOut, bytesIn } = values;
			if ([p50, p95, bytesOut, bytesIn].every((value) => value === undefined)) return { buckets: [] };
			const time = readingTime(request.startTime, request.endTime, request.intervalSeconds * 1000);
			return {
				buckets: [
					{
						timestamp: timestampFromMs(time),
						ttfbP50Millis: p50 ?? Number.NaN,
						ttfbP95Millis: p95 ?? Number.NaN,
						bytesOut: BigInt(bytesOut ?? 0),
						bytesIn: BigInt(bytesIn ?? 0),
					},
				],
			};
		},
	});
	return api;
}

const usageRequests = (api: ReturnType<typeof usageApi>) =>
	api
		.requests(ObservabilityService, "queryMetrics")
		.filter((request) => request.params!.metricName === BUCKET_METRICS.requests);

const rect = (element: Element) => element.getBoundingClientRect();

/** The page x of row `index` of a chart with 48 rows, read off its four time labels at rows 0, 16, 31 and 47. */
const timeLabels = (chart: Element) =>
	[...chart.querySelectorAll(".recharts-cartesian-axis-tick-value")].filter((label) =>
		/^\d\d:\d\d$/.test(label.textContent),
	);

function rowX(chart: Element, index: number): number {
	const labels = timeLabels(chart);
	const at = (n: number) => rect(labels[n]!).left + rect(labels[n]!).width / 2;
	return at(0) + (index * (at(3) - at(0))) / 47;
}

test("switching the range asks again with the width of its bars", async () => {
	const api = usageApi({ requests: 0.1 });
	await renderSections(api);
	await expect.element(page.getByRole("group", { name: "Requests, last 7d" })).toBeVisible();
	expect(new URLSearchParams(location.search).get("range")).toBeNull();
	const seen = (interval: number) =>
		usageRequests(api).filter((request) => request.params!.intervalSeconds === interval);
	const gateway = (interval: number) =>
		api.requests(ObservabilityService, "queryRequestMetrics").filter((request) => request.intervalSeconds === interval);
	expect(seen(7200)).toHaveLength(1);
	expect(gateway(7200)).toHaveLength(1);
	await page.getByRole("group", { name: "Time range" }).getByRole("button", { name: "24h" }).click();
	await expect.element(page.getByRole("group", { name: "Requests, last 24h" })).toBeVisible();
	expect(seen(1800)).toHaveLength(1);
	expect(gateway(1800)).toHaveLength(1);
	expect(new URLSearchParams(location.search).get("range")).toBe("24h");
	await page.getByRole("group", { name: "Time range" }).getByRole("button", { name: "30d" }).click();
	await expect.element(page.getByRole("group", { name: "Requests, last 30d" })).toBeVisible();
	const [last] = seen(43200);
	const span = maybeTsMs(last!.params!.endTime)! - maybeTsMs(last!.params!.startTime)!;
	expect(span).toBe(30 * 86_400_000);
	expect(usageRequests(api)[0]).toMatchObject({
		scope: { workspaceId: "ws-1", resourceIds: ["res-bucket"] },
		params: { aggregation: "rate", groupByAttribute: "outcome" },
	});
	expect(api.requests(ObservabilityService, "queryRequestMetrics")[0]).toMatchObject({
		workspaceId: "ws-1",
		resourceIds: ["res-bucket"],
		combinePaths: true,
	});
});

test("request bars stack OK, 4xx and 5xx at the step they happened in", async () => {
	const api = usageApi({ requests: 0.1, clientErrors: 0.02, serverErrors: 0.01 });
	await page.viewport(1000, 900);
	await renderSections(api, { query: "?range=24h" });
	const chart = page.getByRole("group", { name: "Requests, last 24h" });
	await expect.element(chart.getByText("5xx")).toBeVisible();
	const element = chart.element();
	await expect.poll(() => timeLabels(element).length).toBe(4);
	await expect.poll(() => element.querySelectorAll(".recharts-bar-rectangle").length).toBeGreaterThan(0);
	const stacks = [...element.querySelectorAll(".recharts-bar")].map((bar) =>
		[...bar.querySelectorAll(".recharts-bar-rectangle")].map((r) => rect(r)).filter((box) => box.height > 0),
	);
	const [ok, clientErrors, serverErrors] = stacks.map((boxes) => boxes[0]);
	expect(stacks.map((boxes) => boxes.length)).toEqual([1, 1, 1]);
	const centre = ok!.left + ok!.width / 2;
	expect(Math.abs(centre - rowX(element, 36))).toBeLessThan(2);
	expect(clientErrors!.bottom).toBeCloseTo(ok!.top, 0);
	expect(serverErrors!.bottom).toBeCloseTo(clientErrors!.top, 0);
	// 180 requests in the step: 126 OK, 36 4xx and 18 5xx.
	expect(ok!.height / clientErrors!.height).toBeCloseTo(126 / 36, 0);
	expect(clientErrors!.height / serverErrors!.height).toBeCloseTo(2, 0);
	await userEvent.hover(element, { position: { x: centre - rect(element).left, y: 60 } });
	await expect.element(page.getByText("126")).toBeVisible();
	await expect.element(page.getByText("36", { exact: true })).toBeVisible();
	await expect.element(page.getByText("18", { exact: true })).toBeVisible();
});

test("data transfer reads bytes per step, with latency beside it", async () => {
	const api = usageApi({ requests: 0.1, bytesOut: 1_800_000, bytesIn: 900_000, p50: 12, p95: 1500 });
	await page.viewport(1400, 900);
	await renderSections(api, { query: "?range=24h" });
	const transfer = page.getByRole("group", { name: "Data transfer, last 24h" });
	await expect.element(transfer.getByText("Out")).toBeVisible();
	const element = transfer.element();
	await expect.poll(() => timeLabels(element).length).toBe(4);
	await userEvent.hover(element, { position: { x: rowX(element, 36) - rect(element).left, y: 60 } });
	await expect.element(page.getByText("1.8 MB")).toBeVisible();
	await expect.element(page.getByText("900 KB")).toBeVisible();
	const latency = page.getByRole("group", { name: "Latency, last 24h" });
	await expect.poll(() => timeLabels(latency.element()).length).toBe(4);
	await userEvent.hover(latency.element(), {
		position: { x: rowX(latency.element(), 36) - rect(latency.element()).left, y: 60 },
	});
	await expect.element(latency.getByText("1.5s")).toBeVisible();
	await expect.element(latency.getByText("12ms")).toBeVisible();
});

test("a range without traffic says so instead of drawing empty charts", async () => {
	await renderSections(usageApi({}));
	await expect.element(page.getByText("No traffic in this range")).toBeVisible();
	await expect.element(page.getByRole("group", { name: /^Requests/ })).not.toBeInTheDocument();
});
