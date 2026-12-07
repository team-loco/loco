import { Code, ConnectError } from "@connectrpc/connect";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { expect, test } from "vitest";
import { page } from "vitest/browser";
import { renderTraces, rootName, stamp, start, traceApi, traceId, drawer, flame } from "./trace-fixture";

function infrastructureApi() {
	const fixture = traceApi();
	for (const span of fixture.spans) {
		span.resourceId = "res-1";
		Object.assign(span.resourceAttributes, {
			"loco.replica": "checkout-abc-123",
			"k8s.pod.start_time": new Date(start - 3600_000).toISOString(),
			"loco.region": "us-ca-1",
		});
	}
	delete fixture.spans[6]!.resourceAttributes["loco.replica"];
	fixture.spans[5]!.resourceAttributes["loco.replica"] = "catalog-def-456";
	let mode = "normal";
	fixture.api.on(ObservabilityService, {
		queryMetrics: (req) => {
			if (mode === "error") throw new ConnectError("Replica metrics unavailable", Code.Internal);
			if (mode === "empty") return { series: [] };
			let values = [512, 1024, 256];
			switch (req.params!.metricName) {
				case "k8s.pod.cpu.usage":
					values = [0.15, 0.46, 0.225];
					break;
				case "k8s.pod.cpu.limit.utilization":
					values = [0.3, 0.92, 0.45];
					break;
				case "k8s.pod.memory.working_set":
					values = [0.4, 0.6, 0.5].map((v) => v * 512 * 1024 * 1024);
					break;
				case "k8s.pod.memory.limit.utilization":
					values = [0.4, 0.6, 0.5];
					break;
				case "k8s.pod.network.io":
					if (req.params!.attributes["direction"] === "receive") values = [1024, 2048, 512];
					break;
			}
			return {
				series: [
					["other-pod-999", 0.1],
					["checkout-abc-123", 1],
					["catalog-def-456", 0.5],
				].map(([pod, scale]) => ({
					resourceId: "res-1",
					labels: { "loco.replica": String(pod) },
					points: [-900, -60, 60, 120].map((offset, i) => ({
						timestamp: stamp(offset * 1000),
						value: values[Math.max(0, i - 1)]! * Number(scale),
					})),
				})),
			};
		},
	});
	fixture.api.on(EventService, {
		listEvents: (req) => ({
			events: [
				{
					id: "degraded",
					seq: 2n,
					type: "resource.degraded",
					title: "Degraded in us-ca-1",
					message: "Container exited with code 137",
					resourceId: "res-1",
					severity: "normal",
					region: "us-ca-1",
					occurredAt: stamp(-120_000),
				},
				{
					id: "ready",
					seq: 1n,
					type: "deployment.ready",
					title: "Deploy ready in us-ca-1",
					resourceId: "res-1",
					severity: "normal",
					region: "us-ca-1",
					occurredAt: stamp(-1800_000),
				},
			].filter((event) => Number(event.occurredAt.seconds) >= Number(req.startTime?.seconds ?? 0n)),
		}),
	});
	return {
		...fixture,
		mode: (value: string) => {
			mode = value;
		},
	};
}

const infra = () => drawer().getByRole("region", { name: "Trace infrastructure" });

test("infrastructure scopes six metric reads to the selected replica and shows units, limits and diagnostic events", async () => {
	const { api } = infrastructureApi();
	const { router } = await renderTraces(api, `&trace=${traceId}&span=000000000000000b`);
	await drawer().getByRole("tab", { name: "Infrastructure", exact: true }).click();
	await expect.element(infra().getByText(/Up .* when this ran/)).toBeVisible();
	const cpu = infra().getByRole("region", { name: "CPU for checkout-abc-123", exact: true });
	const memory = infra().getByRole("region", { name: "Memory for checkout-abc-123", exact: true });
	const network = infra().getByRole("region", { name: "Network for checkout-abc-123", exact: true });
	await expect.element(cpu.getByLabelText("CPU at trace start")).toMatchTextContent("0.15 vCPU");
	await expect.element(cpu.getByText("0.46 vCPU", { exact: true })).toBeVisible();
	await expect.element(cpu).toMatchTextContent("near the limit");
	await expect.element(memory.getByLabelText("Memory at trace start")).toMatchTextContent("205 Mi");
	await expect.element(memory.getByText("307 Mi", { exact: true })).toBeVisible();
	await expect.element(cpu.getByText("limit 0.5 vCPU", { exact: true })).toBeVisible();
	await expect.element(memory.getByText("limit 512 Mi", { exact: true })).toBeVisible();
	await expect.element(memory).not.toMatchTextContent("near the limit");
	const charts = [
		[cpu, "CPU"],
		[memory, "Memory"],
		[network, "Network"],
	] as const;
	for (const [chart, title] of charts) {
		await expect.element(chart.getByRole("group", { name: `${title} usage`, exact: true })).toBeVisible();
		await expect
			.element(chart.getByRole("group", { name: `Events on ${title}`, exact: true }).getByRole("button"))
			.toHaveLength(1);
	}
	const chart = cpu.getByRole("group", { name: "CPU usage", exact: true });
	const grid = chart.element().querySelector(".recharts-cartesian-grid")!.getBoundingClientRect();
	const bounds = chart.element().getBoundingClientRect();
	const band = chart.element().querySelector(".recharts-reference-area")!.getBoundingClientRect();
	const marker = cpu
		.getByRole("button", { name: /^Degraded in us-ca-1, / })
		.element()
		.getBoundingClientRect();
	const expected = band.x - (grid.width * 120) / 1200;
	expect(Math.abs(marker.x + marker.width / 2 - expected)).toBeLessThan(3);
	await expect.element(network.getByText(/^limit /)).toHaveLength(0);
	await chart.hover({ position: { x: grid.x - bounds.x + grid.width * 0.55, y: grid.y - bounds.y + grid.height / 2 } });
	await expect.element(cpu.getByLabelText("CPU at cursor")).toMatchTextContent("0.46 vCPU at ");
	await expect.element(memory.getByLabelText("Memory at cursor")).toMatchTextContent("307 Mi at ");
	await expect.element(network.getByLabelText("Network at cursor")).toMatchTextContent(" B/s at ");
	await expect.element(cpu.getByLabelText("CPU at trace start")).not.toBeInTheDocument();
	for (const name of ["Memory", "Network"])
		await expect.element(infra().getByLabelText(`${name} at trace start`)).not.toBeInTheDocument();
	const axisLabels = network.element().querySelectorAll(".recharts-yAxis-tick-labels text");
	expect(axisLabels.length).toBeGreaterThan(0);
	for (const label of axisLabels) expect(label.textContent).toMatch(/B\/s$/);
	const times = charts.map(([panel, title]) => {
		return panel.getByLabelText(`${title} at cursor`).element().textContent.split(" at ").at(-1);
	});
	expect(new Set(times).size).toBe(1);
	await drawer().getByRole("heading", { name: rootName, exact: true }).hover();
	await expect.element(cpu.getByLabelText("CPU at trace start")).toMatchTextContent("0.15 vCPU");
	await expect.element(memory.getByLabelText("Memory at trace start")).toMatchTextContent("205 Mi");
	const eventMarker = cpu.getByRole("button", { name: /^Degraded in us-ca-1, / });
	await eventMarker.hover();
	await expect.element(page.getByRole("tooltip")).toMatchTextContent("Degraded in us-ca-1");
	expect(eventMarker.element().getAttribute("title")).toBeNull();
	expect(api.requests(ObservabilityService, "queryMetrics")).toHaveLength(6);
	for (const req of api.requests(ObservabilityService, "queryMetrics"))
		expect(req).toMatchObject({
			scope: { resourceIds: ["res-1"], environmentId: "env-production" },
			params: { region: "us-ca-1" },
			byPod: true,
		});
	expect(new Set(api.requests(ObservabilityService, "queryMetrics").map((req) => req.params!.metricName))).toEqual(
		new Set([
			"k8s.pod.cpu.usage",
			"k8s.pod.cpu.limit.utilization",
			"k8s.pod.memory.working_set",
			"k8s.pod.memory.limit.utilization",
			"k8s.pod.network.io",
		]),
	);
	const networkRequests = api
		.requests(ObservabilityService, "queryMetrics")
		.filter((req) => req.params!.metricName === "k8s.pod.network.io");
	expect(networkRequests.map((req) => req.params!.attributes["direction"]).toSorted()).toEqual(["receive", "transmit"]);
	for (const req of networkRequests) expect(req.params!.aggregation).toBe("rate");
	await drawer()
		.getByRole("tab", { name: /^Events/ })
		.click();
	const events = drawer().getByRole("region", { name: "Trace events" });
	const degraded = events.getByRole("button", { name: "Open Degraded in us-ca-1 in Events", exact: true });
	await expect.element(degraded).toMatchTextContent("Container exited with code 137");
	await expect.element(degraded).toMatchTextContent("checkout");
	await expect.element(degraded).toMatchTextContent("2m before");
	await events.getByRole("button", { name: "±1h", exact: true }).click();
	await expect.element(events.getByRole("listitem")).toHaveLength(2);
	await expect.element(drawer().getByRole("tab", { name: /^Events/ })).toMatchTextContent(/^Events\s*2$/);
	await drawer().getByRole("tab", { name: "Infrastructure", exact: true }).click();
	await expect
		.element(infra().getByRole("button", { name: "±1h", exact: true }))
		.toHaveAttribute("aria-pressed", "true");
	await expect.poll(() => api.requests(ObservabilityService, "queryMetrics").length).toBe(12);
	await expect
		.element(cpu.getByRole("group", { name: "Events on CPU", exact: true }).getByRole("button"))
		.toHaveLength(2);
	expect(
		api
			.requests(EventService, "listEvents")
			.some((req) => Number(req.endTime!.seconds - req.startTime!.seconds) >= 1200),
	).toBe(true);
	for (const req of api.requests(ObservabilityService, "queryMetrics").slice(6))
		expect(Number(req.params!.endTime!.seconds - req.params!.startTime!.seconds)).toBeGreaterThanOrEqual(7200);
	await drawer()
		.getByRole("tab", { name: /^Logs / })
		.click();
	expect(api.requests(ObservabilityService, "queryLogs")).toHaveLength(1);
	await drawer()
		.getByRole("tab", { name: /^Events/ })
		.click();
	await degraded.click();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("view")).toBe("events");
	expect(new URLSearchParams(router.state.location.search).get("q")).toBe("@resource:checkout");
});

test("infrastructure follows a new pod, explains missing identity, and distinguishes missing metrics from failures", async () => {
	const fixture = infrastructureApi();
	await renderTraces(fixture.api, `&trace=${traceId}&span=0000000000000007`);
	await drawer().getByRole("tab", { name: "Infrastructure", exact: true }).click();
	await expect
		.element(infra().getByText("No replica identity was recorded for this span.", { exact: true }))
		.toBeVisible();
	await flame()
		.getByRole("button", { name: /GetProduct · OLJCESPC7Z,/ })
		.click();
	const cpu = infra().getByRole("region", { name: "CPU for catalog-def-456", exact: true });
	await expect.element(cpu.getByLabelText("CPU at trace start")).toMatchTextContent("0.075 vCPU");
	await expect.element(cpu.getByText("0.23 vCPU", { exact: true })).toBeVisible();
	await expect.element(cpu).not.toMatchTextContent("near the limit");
	fixture.mode("empty");
	await infra().getByRole("button", { name: "±5m", exact: true }).click();
	await expect.element(infra().getByText("No metrics in this range", { exact: true })).toHaveLength(3);
	fixture.mode("error");
	await infra().getByRole("button", { name: "±30m", exact: true }).click();
	await expect.element(infra().getByRole("alert").first()).toMatchTextContent("Replica metrics unavailable");
	fixture.mode("normal");
	await infra().getByRole("button", { name: "±1h", exact: true }).click();
	await expect.element(cpu.getByRole("group", { name: "CPU usage", exact: true })).toBeVisible();
	await flame()
		.getByRole("button", { name: /POST \/payments\/authorize,/ })
		.click();
	await expect
		.element(
			infra()
				.getByRole("region", { name: "CPU for checkout-abc-123", exact: true })
				.getByLabelText("CPU at trace start"),
		)
		.toMatchTextContent("0.15 vCPU");
	await expect
		.element(infra().getByRole("button", { name: "±1h", exact: true }))
		.toHaveAttribute("aria-pressed", "true");
	await page.viewport(390, 844);
	const networkChart = infra().getByRole("group", { name: "Network usage", exact: true });
	networkChart.element().scrollIntoView();
	await expect.element(networkChart).toBeVisible();
	expect(document.documentElement.scrollWidth).toBeLessThanOrEqual(innerWidth);
});
