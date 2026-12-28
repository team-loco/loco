import { ObservabilityAdminService } from "@gen/loco/admin/v1/observability_pb";
import { MetricChart } from "@/pages/observability/MetricChart";
import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Route, Routes } from "react-router";
import { expect, test, vi } from "vitest";
import { page, userEvent } from "vitest/browser";

import { ClusterAdminService } from "@gen/loco/cluster/v1/cluster_pb";
import {
	LogEntrySchema,
	LogLevel,
	MetricGroup,
	ObservabilityService,
	TraceSpanSchema,
	TraceStatus,
} from "@gen/loco/observability/v1/observability_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { SystemObservability } from "@/pages/system/Observability";

import { renderConsole } from "../fixture";
import { syntaxError, wholeTrace } from "../observability/trace-fixture";
import { systemApi } from "./system-fixture";

const traceId = "5b8aa5a2d2c872e8321cf37308d69df2";
const root = "POST /v1/applications";
const clusterId = "cls-worker-1";

async function setup(route = "/system/logs?live=0&range=6h", systemReader = true) {
	await page.viewport(1280, 900);
	const now = Date.now();
	const stamp = (seconds: number) => timestampFromMs(now - seconds * 1000);
	const entries = [
		[5, LogLevel.INFO, "request served", "loco-api", "control-plane"],
		[9, LogLevel.WARN, "slow query on organizations", "loco-api", "control-plane"],
		[14, LogLevel.INFO, "reconciled application", "loco-controller", clusterId],
	] as const;
	const logs = entries.map(([seconds, level, body, component, cluster]) =>
		create(LogEntrySchema, {
			timestamp: stamp(seconds),
			level,
			body,
			resourceAttributes: { "service.name": component, "loco.cluster.id": cluster },
		}),
	);
	const spans = [
		create(TraceSpanSchema, {
			traceId,
			spanId: "00000000000000a1",
			name: root,
			kind: "Server",
			serviceName: "loco-api",
			startTime: stamp(60),
			durationNanos: 40_000_000n,
			statusCode: "Ok",
			resourceAttributes: { "service.name": "loco-api", "loco.cluster.id": "control-plane" },
		}),
		create(TraceSpanSchema, {
			traceId,
			spanId: "00000000000000a2",
			parentSpanId: "00000000000000a1",
			name: "INSERT applications",
			kind: "Client",
			serviceName: "loco-api",
			startTime: stamp(59.995),
			durationNanos: 12_000_000n,
			statusCode: "Ok",
		}),
	];
	const api = systemApi()
		.on(TokenService, {
			getScopes: () => ({
				scopes: systemReader
					? [{ entityType: EntityType.SYSTEM, scope: Scope.READ }]
					: [{ entityType: EntityType.ORGANIZATION, entityId: "org-member", scope: Scope.READ }],
			}),
		})
		.on(ClusterAdminService, {
			listClusters: () => ({ clusters: [{ id: clusterId, name: "us-ca-1", region: "us-ca-1" }] }),
			listTelemetryFreshness: () => ({
				clusters: [{ clusterId: "control-plane", lastReceivedAt: stamp(30) }, { clusterId }],
			}),
			listOrgTelemetryStorage: () => ({
				totalBytes: 10_000_000_000n,
				orgs: [
					{
						orgId: "org-acme",
						name: "Acme",
						logBytes: 3_000_000_000n,
						metricBytes: 900_000_000n,
						traceBytes: 100_000_000n,
					},
					{ orgId: "", logBytes: 1_000_000_000n },
					{ orgId: "org-gone", metricBytes: 20_000_000n },
				],
				unattributed: { logBytes: 500_000_000n },
			}),
			listCollectorFreshness: () => ({
				clusters: [
					{
						clusterId: "control-plane",
						collectorsReporting: 4,
						staleCollectorCount: 1,
						staleCollectors: ["cluster-collector-0"],
						missingNodeCount: 2,
						missingNodes: ["node-a"],
					},
					{ clusterId },
				],
			}),
		})
		.on(ObservabilityAdminService, {
			queryLogs: (request) => ({
				entries: logs.filter((entry) => {
					const isTraceQuery = request.params!.query.includes("trace:");
					const matchesComponent =
						!request.params!.query.includes("component:") ||
						request.params!.query.includes(`component:${entry.resourceAttributes["service.name"]}`);
					return !isTraceQuery && matchesComponent;
				}),
			}),
			queryLogBuckets: () => ({ buckets: [{ startTime: stamp(10), level: LogLevel.INFO, count: 1n }] }),
			queryMetrics: (request) => {
				if (request.params!.query === "timeout")
					throw syntaxError("metrics have no message to search; filter by key:value", 1);
				const collector = request.params!.metricName.startsWith("otelcol_") ? "node-collector" : "";
				const sender = request.params!.attributes["component"] ?? collector;
				const named = [...request.params!.query.matchAll(/component:([\w-]+)(\*?)/g)];
				const matches =
					named.length === 0 ||
					named.some(([, name = "", star]) => (star === "*" ? sender.startsWith(name) : sender === name));
				if (!matches) return { series: [] };
				const points = [
					{ timestamp: stamp(900), value: 2 },
					{ timestamp: stamp(300), value: 3 },
				];
				const byCluster = request.groupBy === MetricGroup.CLUSTER;
				const twoClusters = ["pgxpool.max_connections", "loco.postgres.connections", "loco.postgres.connections.max"];
				const clusters = twoClusters.includes(request.params!.metricName)
					? ["control-plane", clusterId]
					: ["control-plane"];
				const pods =
					request.params!.metricName === "pgxpool.acquired_connections" ? ["loco-api-0", "loco-api-1"] : ["loco-api-0"];
				return {
					series: byCluster
						? clusters.map((id) => ({ labels: { "loco.cluster.id": id }, points }))
						: pods.map((pod) => ({ labels: { "loco.cluster.id": "control-plane", "loco.replica": pod }, points })),
				};
			},
			listTraces: ({ params }) => ({
				totalCount: 1n,
				summaries: [
					{
						traceId,
						rootSpanName: root,
						serviceName: "loco-api",
						startTime: stamp(60),
						durationNanos: 40_000_000n,
						status: TraceStatus.OK,
						spanCount: 2n,
						availableAttributeKeys: params!.includeAttributeKeys ? ["service.name"] : [],
						attributes: params!.attributeKeys.includes("service.name") ? { "service.name": "loco-api" } : {},
					},
				],
			}),
			queryTraceBuckets: () => ({
				buckets: [],
				total: { traceCount: 1n, errorCount: 0n, p50DurationNanos: 40_000_000n, p95DurationNanos: 40_000_000n },
			}),
			getTrace: () => wholeTrace(spans),
			async *tailLogs() {
				yield await Promise.resolve({ entries: [], cursor: "c1" });
			},
		});
	return await renderConsole(
		<Routes>
			<Route path="logs" element={<SystemObservability view="logs" />} />
			<Route path="metrics" element={<SystemObservability view="metrics" />} />
			<Route path="traces" element={<SystemObservability view="traces" />} />
		</Routes>,
		{ api, route, path: "/system/*" },
	);
}

const telemetryMethods = [
	"queryLogs",
	"queryLogBuckets",
	"queryMetrics",
	"listTraces",
	"queryTraceBuckets",
	"getTrace",
	"tailLogs",
] as const;

for (const view of ["logs", "metrics", "traces"])
	test(`a member without system scope cannot open ${view} or request telemetry`, async () => {
		const { api } = await setup(`/system/${view}`, false);
		await expect.element(page.getByRole("heading", { name: "Page not found", exact: true })).toBeVisible();
		for (const method of telemetryMethods) expect(api.requests(ObservabilityAdminService, method)).toHaveLength(0);
		expect(api.requests(ObservabilityService, "queryRequestMetrics")).toHaveLength(0);
	});

test("system logs filter components and carry the range and filter to applicable metrics", async () => {
	const { api, router } = await setup();
	await expect.element(page.getByRole("heading", { level: 1, name: "Logs", exact: true })).toBeVisible();
	const lines = page.getByRole("region", { name: "Log lines" });
	await expect.element(lines).toMatchTextContent(/request served/);
	await expect.element(lines).toMatchTextContent(/reconciled application/);
	for (const name of ["Component", "Cluster"])
		await expect.element(lines.getByRole("columnheader", { name, exact: true })).toBeVisible();
	await expect.element(lines.getByRole("columnheader", { name: "Resource", exact: true })).not.toBeInTheDocument();
	for (const name of ["Logs", "Metrics", "Traces"])
		await expect.element(page.getByRole("link", { name, exact: true })).toBeVisible();
	const search = page.getByPlaceholder(/^Search messages/);
	await search.click();
	for (const name of [/^component/, /^cluster/]) await expect.element(page.getByRole("option", { name })).toBeVisible();
	await expect.element(page.getByRole("option", { name: /^resource/ })).not.toBeInTheDocument();
	await search.fill("component:loco-api");
	await userEvent.keyboard("{Enter}");
	await userEvent.keyboard("{Escape}");
	await expect.element(lines).not.toMatchTextContent(/reconciled application/);
	await expect.element(lines).toMatchTextContent(/request served/);
	expect(new URLSearchParams(router.state.location.search).get("q")).toBe("component:loco-api");
	await page.getByRole("link", { name: "Metrics", exact: true }).click();
	await expect.element(page.getByRole("heading", { level: 1, name: "Metrics", exact: true })).toBeVisible();
	const params = new URLSearchParams(router.state.location.search);
	expect(params.get("q")).toBe("component:loco-api");
	expect(params.get("range")).toBe("6h");
	await expect.element(page.getByRole("heading", { name: "API", exact: true })).toBeVisible();
	for (const name of ["Build controller", "Agents", "Worker clusters"])
		await expect.element(page.getByRole("heading", { name, exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByRole("heading", { name: "Telemetry pipeline", exact: true })).not.toBeInTheDocument();
	await expect.element(page.getByRole("region", { name: "Open streams", exact: true })).toBeVisible();
	await expect.poll(() => api.requests(ObservabilityAdminService, "queryMetrics").length).toBeGreaterThan(0);
	const stores = /^loco\.(clickhouse|postgres)\./;
	const perCluster = new Set(["k8s.deployment.available", "pgxpool.max_connections"]);
	for (const request of api.requests(ObservabilityAdminService, "queryMetrics")) {
		expect(request.params!.query).toBe("component:loco-api");
		expect(request.params!.attributes["component"]).toBe("loco-api");
		const split = perCluster.has(request.params!.metricName) || stores.test(request.params!.metricName);
		expect(request.groupBy).toBe(split ? MetricGroup.CLUSTER : MetricGroup.POD);
	}
	expect(distinctMetrics(api)).toBe(24);
	await expect.element(page.getByRole("heading", { name: "Data stores", exact: true })).toBeVisible();
	const failed = api
		.requests(ObservabilityAdminService, "queryMetrics")
		.filter(
			(request) => request.params!.metricName === "rpc.server.call.duration" && request.params!.attributeIn.length > 0,
		);
	expect(failed).toHaveLength(1);
	expect(failed[0]?.params?.aggregation).toBe("rate");
	expect(failed[0]?.params?.attributeIn).toMatchObject([
		{
			key: "rpc.response.status_code",
			values: ["UNKNOWN", "DEADLINE_EXCEEDED", "UNIMPLEMENTED", "INTERNAL", "UNAVAILABLE", "DATA_LOSS"],
		},
	]);
	// Each pod draws a line and each cluster's pool size a dashed one.
	const connections = page.getByRole("region", { name: "Database connections", exact: true });
	const curves = () => connections.element().querySelectorAll(".recharts-line-curve");
	await expect.poll(() => curves().length).toBe(4);
	expect([...curves()].filter((line) => (line.getAttribute("stroke-dasharray") ?? "") !== "")).toHaveLength(2);
	for (const method of ["queryLogs", "queryLogBuckets"] as const) {
		expect(api.requests(ObservabilityAdminService, method).length).toBeGreaterThan(0);
	}
	expect(
		api
			.requests(ObservabilityAdminService, "queryLogs")
			.some((request) => request.params!.query === "component:loco-api"),
	).toBe(true);
});

test("metric tooltip labels and values remain readable on a phone", async () => {
	await page.viewport(390, 844);
	const now = Date.now();
	const samples = [
		{ name: "loco-staging-us-ca-1 · loco-controller-7dfbcb6857-bqjwb", value: 0.32 },
		{ name: "loco-staging-us-ca-1 · loco-controller-7dfbcb6857-cgnrm", value: 0.46 },
	];
	const series = samples.map((sample, index) => ({
		key: String(index),
		name: sample.name,
		color: `var(--series-${String(index)})`,
		dashed: false,
		limits: [],
		points: [
			{ t: now - 60_000, v: sample.value },
			{ t: now, v: sample.value },
		],
	}));
	await renderConsole(
		<section aria-label="CPU">
			<MetricChart
				title="CPU"
				series={series}
				from={now - 60_000}
				to={now}
				fmt={(value) => `${value.toFixed(2)} vCPU`}
				unit=" vCPU"
				height={240}
				highlight={null}
				markers={[]}
				actions={() => []}
			/>
		</section>,
		{ api: systemApi(), route: "/system/metrics" },
	);
	const chart = page.getByRole("region", { name: "CPU", exact: true });
	await expect.poll(() => chart.element().querySelectorAll(".recharts-line-curve").length).toBe(2);
	const bounds = chart.element().getBoundingClientRect();
	await userEvent.pointer({ coords: { x: bounds.x + bounds.width * 0.65, y: bounds.y + bounds.height * 0.6 } });
	await expect.poll(() => chart.element().querySelectorAll("[data-tooltip-row]").length).toBe(2);
	for (const sample of samples) {
		const label = chart.getByText(sample.name, { exact: true });
		const value = chart.getByText(`${sample.value.toFixed(2)} vCPU`, { exact: true });
		await expect.element(label).toBeVisible();
		await expect.element(value).toBeVisible();
		for (const item of [label.element(), value.element()]) {
			const box = item.getBoundingClientRect();
			expect(box.left).toBeGreaterThanOrEqual(0);
			expect(box.right).toBeLessThanOrEqual(390);
			expect(item.scrollWidth).toBeLessThanOrEqual(item.clientWidth);
			expect(item.scrollHeight).toBeLessThanOrEqual(item.clientHeight);
		}
		expect(label.element().getBoundingClientRect().right).toBeLessThanOrEqual(
			value.element().getBoundingClientRect().left,
		);
	}
});

test("cluster suggestions search names but send ingestion IDs", async () => {
	const { api, router } = await setup("/system/metrics?range=6h");
	await expect.element(page.getByRole("button", { name: /Past 6 hours/ })).toBeVisible();
	const search = page.getByPlaceholder("Filter as in component:loco-api or cluster:…");
	await search.fill("cluster:");
	await expect
		.element(page.getByRole("option", { name: 'cluster:"Control plane" control-plane', exact: true }))
		.toBeVisible();
	const cluster = page.getByRole("option", { name: `cluster:us-ca-1 ${clusterId}`, exact: true });
	await expect.element(cluster).toBeVisible();
	await search.fill("cluster:us-ca-1");
	await expect
		.element(page.getByRole("option", { name: 'cluster:"Control plane" control-plane', exact: true }))
		.not.toBeInTheDocument();
	await cluster.click();
	await userEvent.keyboard("{Escape}");
	await expect
		.poll(
			() =>
				api
					.requests(ObservabilityAdminService, "queryMetrics")
					.filter((request) => request.params!.query === `cluster:${clusterId}`).length,
		)
		.toBeGreaterThan(0);
	expect(new URLSearchParams(router.state.location.search).get("q")).toBe(`cluster:${clusterId}`);
});

const metricsRoute = "/system/metrics?range=6h";

/** How many different reads the page sent, whatever each one's refreshes. */
function distinctMetrics(api: Awaited<ReturnType<typeof setup>>["api"]) {
	const reads = api
		.requests(ObservabilityAdminService, "queryMetrics")
		.map(({ groupBy, topGroups, params }) =>
			JSON.stringify([
				groupBy,
				topGroups,
				params!.metricName,
				params!.aggregation,
				params!.attributes,
				params!.attributeIn,
			]),
		);
	return new Set(reads).size;
}

function metricRequests(api: Awaited<ReturnType<typeof setup>>["api"], match: (name: string) => boolean) {
	return api.requests(ObservabilityAdminService, "queryMetrics").filter((request) => match(request.params!.metricName));
}

test("a component prefix is sent for every section, and sections that answer empty are hidden", async () => {
	const { api } = await setup(`${metricsRoute}&q=${encodeURIComponent("component:loco-build*")}`);
	await expect.element(page.getByRole("heading", { name: "Build controller", exact: true })).toBeVisible();
	for (const name of ["API", "Data stores", "Worker clusters", "Telemetry pipeline"])
		await expect.element(page.getByRole("heading", { name, exact: true })).not.toBeInTheDocument();
	expect(distinctMetrics(api)).toBe(85);
	for (const request of metricRequests(api, () => true)) expect(request.params!.query).toBe("component:loco-build*");
});

test("a component without a section of its own is sent for every section and shows where it has data", async () => {
	const { api } = await setup(`${metricsRoute}&q=${encodeURIComponent("component:node-collector")}`);
	await expect.element(page.getByRole("heading", { name: "Telemetry pipeline", exact: true })).toBeVisible();
	await expect.element(page.getByRole("heading", { name: "API", exact: true })).not.toBeInTheDocument();
	expect(distinctMetrics(api)).toBe(85);
});

test("a group is sent whole, region terms draw regional lines, and a rejected query shows its error", async () => {
	const query = `(cluster:${clusterId} OR cluster:control-plane) region:us-ca-1`;
	const { api, router } = await setup(`${metricsRoute}&q=${encodeURIComponent(query)}`);
	await expect.poll(() => metricRequests(api, () => true).length).toBeGreaterThan(0);
	for (const request of metricRequests(api, () => true)) {
		expect(request.params!.query).toBe(query);
		expect(request.params!.byRegion).toBe(true);
		expect(request.params!.regions).toEqual([]);
	}
	const rows = page.getByRole("table", { name: "Telemetry by cluster", exact: true }).getByRole("row");
	await expect.element(rows.filter({ hasText: "us-ca-1" })).toBeVisible();
	await expect.element(rows.filter({ hasText: "Control plane" })).not.toBeInTheDocument();
	const carried = (name: string) =>
		new URL(page.getByRole("link", { name, exact: true }).element().getAttribute("href")!, location.origin)
			.searchParams;
	expect(carried("Logs").get("q")).toBe(query);
	expect(carried("Traces").get("q")).toBe(`(cluster:${clusterId} OR cluster:control-plane)`);
	const search = page.getByRole("combobox", { name: "Search and filter" });
	await search.fill("timeout");
	await userEvent.keyboard("{Escape}{Enter}");
	await expect.element(page.getByRole("alert")).toMatchTextContent("metrics have no message to search");
	expect(new URLSearchParams(router.state.location.search).get("q")).toBe("timeout");
	await expect.element(page.getByRole("heading", { name: "API", exact: true })).not.toBeInTheDocument();
});

test("picking a second component reads both sections", async () => {
	const { router } = await setup(`${metricsRoute}&q=component:loco-api`);
	const search = page.getByRole("combobox", { name: "Search and filter" });
	await search.fill("component:loco-contr");
	await page.getByRole("option", { name: /^component:loco-controller/ }).click();
	await userEvent.keyboard("{Escape}");
	await expect
		.poll(() => new URLSearchParams(router.state.location.search).get("q"))
		.toBe("(component:loco-api OR component:loco-controller)");
	for (const name of ["API", "Application controller"])
		await expect.element(page.getByRole("heading", { name, exact: true })).toBeVisible();
	await expect.element(page.getByRole("heading", { name: "Dashboard", exact: true })).not.toBeInTheDocument();
});

test("clearing a cluster filter restores every metric group", async () => {
	const { router } = await setup(`${metricsRoute}&q=${encodeURIComponent(`cluster:${clusterId}`)}`);
	const clear = page.getByRole("button", { name: "Clear", exact: true });
	await expect.element(clear).toBeVisible();
	expect(new URLSearchParams(router.state.location.search).get("q")).toBe(`cluster:${clusterId}`);
	await clear.click();
	await expect.poll(() => new URLSearchParams(router.state.location.search).get("q")).toBe(null);
	await userEvent.keyboard("{Escape}");
	for (const name of [
		"API",
		"Observability proxy",
		"Dashboard",
		"Application controller",
		"Build controller",
		"Agents",
		"Data stores",
		"Worker clusters",
	])
		await expect.element(page.getByRole("heading", { name, exact: true })).toBeVisible();
	await expect.element(page.getByRole("region", { name: "Reconciles", exact: true })).toHaveLength(2);
});

test("each component compares usage with requests and limits for the same pods", async () => {
	const { api } = await setup(metricsRoute);
	await expect.element(page.getByRole("region", { name: "Memory vs limit", exact: true })).toHaveLength(5);
	const requests = api.requests(ObservabilityAdminService, "queryMetrics");
	for (const component of ["loco-api", "loco-obs-proxy", "loco-controller", "loco-build-controller", "loco-ui"]) {
		const componentRequests = requests.filter((request) => request.params!.attributes["component"] === component);
		for (const metricName of [
			"k8s.pod.memory.working_set",
			"k8s.pod.memory.request.current",
			"k8s.pod.memory.limit.current",
		]) {
			const request = componentRequests.find((item) => item.params!.metricName === metricName);
			expect(request?.groupBy).toBe(MetricGroup.POD);
			expect(request?.params?.startTime).toEqual(componentRequests[0]?.params?.startTime);
			expect(request?.params?.endTime).toEqual(componentRequests[0]?.params?.endTime);
		}
	}
});

test("node CPU is grouped by cluster and every metric request uses installation scope", async () => {
	const { api } = await setup(metricsRoute);
	await expect.element(page.getByRole("region", { name: "Node CPU in use", exact: true })).toBeVisible();
	await expect.poll(() => metricRequests(api, (name) => name === "k8s.node.cpu.usage").length).toBeGreaterThan(0);
	for (const request of metricRequests(api, (name) => name === "k8s.node.cpu.usage"))
		expect(request.groupBy).toBe(MetricGroup.CLUSTER);
});

test("agent metrics are grouped by cluster for the agent component", async () => {
	const { api } = await setup(metricsRoute);
	await expect.element(page.getByRole("region", { name: "Stream connected", exact: true })).toBeVisible();
	await expect.poll(() => metricRequests(api, (name) => name.startsWith("loco.agent.")).length).toBeGreaterThan(0);
	for (const request of metricRequests(api, (name) => name.startsWith("loco.agent."))) {
		expect(request.groupBy).toBe(MetricGroup.CLUSTER);
		expect(request.params!.attributes["component"]).toBe("loco-agent");
	}
});

test("data stores show ClickHouse and PostgreSQL charts with their requests", async () => {
	const { api } = await setup(metricsRoute);
	for (const name of [
		"ClickHouse disk used",
		"ClickHouse disk free",
		"ClickHouse active parts",
		"Most parts in one partition",
		"ClickHouse merges running",
		"ClickHouse failed inserts",
		"PostgreSQL database size",
	])
		await expect.element(page.getByRole("region", { name, exact: true })).toBeVisible();
	const postgres = page.getByRole("region", { name: "PostgreSQL connections", exact: true });
	const postgresCurves = () => postgres.element().querySelectorAll(".recharts-line-curve");
	await expect.poll(() => postgresCurves().length).toBe(4);
	expect([...postgresCurves()].filter((line) => (line.getAttribute("stroke-dasharray") ?? "") !== "")).toHaveLength(2);
	await expect
		.poll(() => metricRequests(api, (name) => name === "loco.clickhouse.inserts.failed").length)
		.toBeGreaterThan(0);
	for (const request of metricRequests(api, (name) => name === "loco.clickhouse.inserts.failed")) {
		expect(request.params!.aggregation).toBe("rate");
		expect(request.params!.attributes["component"]).toBe("loco-api");
	}
});

test("telemetry pipeline charts group queues by pod and the rest by cluster", async () => {
	const { api } = await setup(metricsRoute);
	await expect.element(page.getByRole("heading", { name: "Telemetry pipeline", exact: true })).toBeVisible();
	for (const name of [
		"Collector queue fill",
		"Collector send failures",
		"Collector refused records",
		"Ingested records",
		"Refused export requests",
		"Write latency",
	])
		await expect.element(page.getByRole("region", { name, exact: true })).toBeVisible();
	const queues = new Set(["otelcol_exporter_queue_size", "otelcol_exporter_queue_capacity"]);
	const pipelineRequests = () => metricRequests(api, (name) => /^(otelcol_|loco\.ingest\.)/.test(name));
	await expect
		.poll(() => pipelineRequests().some((request) => request.params!.metricName === "otelcol_exporter_queue_capacity"))
		.toBe(true);
	for (const request of pipelineRequests())
		expect(request.groupBy).toBe(queues.has(request.params!.metricName) ? MetricGroup.POD : MetricGroup.CLUSTER);
});

test("the per-cluster table shows when each cluster last reported and its collector health", async () => {
	await setup(metricsRoute);
	const rows = page.getByRole("table", { name: "Telemetry by cluster", exact: true }).getByRole("row");
	await expect.element(rows.filter({ hasText: "us-ca-1" })).toMatchTextContent(/Never/);
	const controlPlane = rows.filter({ hasText: "Control plane" });
	await expect.element(controlPlane).toMatchTextContent(/just now/);
	await expect.element(controlPlane).toMatchTextContent(/4 reporting\s*1 stale\s*2 missing/);
	await expect.element(controlPlane).toMatchTextContent(/cluster-collector-0, node collector on node-a and 1 more/);
	await expect.element(rows.filter({ hasText: "us-ca-1" })).not.toMatchTextContent(/reporting/);
});

test("metrics navigation opens installation traces", async () => {
	await setup("/system/metrics?range=6h");
	await page.getByRole("link", { name: "Traces", exact: true }).click();
	await expect.element(page.getByRole("heading", { level: 1, name: "Traces", exact: true })).toBeVisible();
});

test("data stores rank organizations by the telemetry disk they take", async () => {
	const { router } = await setup("/system/metrics?range=6h&q=component%3Aloco-api");
	const rows = page.getByRole("table", { name: "Telemetry storage by organization", exact: true }).getByRole("row");
	const acme = rows.filter({ hasText: "Acme" });
	await expect.element(acme).toMatchTextContent(/3\.0 GB.*900 MB.*100 MB.*4\.0 GB.*40\.0%/);
	await expect.element(rows.filter({ hasText: "Loco and its clusters" })).toMatchTextContent(/1\.0 GB.*10\.0%/);
	await expect.element(rows.filter({ hasText: "org-gone (deleted)" })).toMatchTextContent(/20\.0 MB.*0\.2%/);
	await expect.element(rows.filter({ hasText: "Unattributed" })).toMatchTextContent(/500 MB.*5\.0%/);
	await expect.element(rows.nth(1)).toMatchTextContent(/Acme/);
	await acme.getByRole("link", { name: "Acme", exact: true }).click();
	expect(router.state.location.pathname).toBe("/system/orgs/org-acme");
});

test("trace detail, its logs and live tail use installation scope without workspace tabs", async () => {
	const { api } = await setup("/system/traces");
	await expect.element(page.getByRole("heading", { level: 1, name: "Traces", exact: true })).toBeVisible();
	const row = page.getByRole("row", { name: `Open trace ${root}`, exact: true });
	await expect.element(row).toMatchTextContent(/loco-api/);
	await page.getByRole("button", { name: "Add a column", exact: true }).click();
	await page.getByRole("combobox", { name: "Search columns", exact: true }).fill("service.");
	await page.getByRole("option", { name: "service.name", exact: true }).click();
	await userEvent.keyboard("{Escape}");
	await expect.element(page.getByRole("columnheader", { name: "service.name", exact: true })).toBeVisible();
	expect(api.requests(ObservabilityAdminService, "listTraces").at(-1)?.params).toMatchObject({
		traceIds: [traceId],
		attributeKeys: ["service.name"],
	});
	await expect.element(row.getByRole("cell", { name: "loco-api", exact: true })).toHaveLength(2);
	expect(api.requests(ObservabilityService, "listTraces")).toHaveLength(0);
	await row.click();
	const drawer = page.getByRole("dialog", { name: root, exact: true });
	await expect.element(drawer).toBeVisible();
	await expect.element(drawer.getByRole("tab", { name: /^Logs/ })).toBeVisible();
	await expect.element(drawer.getByRole("tab", { name: /^Events/ })).not.toBeInTheDocument();
	await expect.element(drawer.getByRole("tab", { name: "Infrastructure", exact: true })).not.toBeInTheDocument();
	await expect
		.poll(() =>
			api
				.requests(ObservabilityAdminService, "queryLogs")
				.some((request) => request.params!.query === `trace:${traceId}`),
		)
		.toBe(true);
	for (const method of ["listTraces", "queryTraceBuckets", "getTrace"] as const) {
		expect(api.requests(ObservabilityAdminService, method).length).toBeGreaterThan(0);
	}
	await userEvent.keyboard("{Escape}");
	await expect.element(drawer).not.toBeInTheDocument();
	await page.getByRole("link", { name: "Logs", exact: true }).click();
	await expect.poll(() => api.requests(ObservabilityAdminService, "tailLogs").length).toBeGreaterThan(0);
});

test("system metric comparisons retain successful lines during a shared-window refresh", async () => {
	vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
	const now = Date.now();
	let hold = false;
	const response = {
		series: [
			{
				labels: { "loco.cluster.id": "control-plane", "loco.replica": "controller-a" },
				points: [
					{ timestamp: timestampFromMs(now - 60_000), value: 1 },
					{ timestamp: timestampFromMs(now), value: 1 },
				],
			},
		],
	};
	const api = systemApi();
	const refreshed = api.hold<typeof response>();
	api.on(ObservabilityAdminService, { queryMetrics: async () => (hold ? await refreshed.response : response) });
	await renderConsole(<SystemObservability view="metrics" />, {
		api,
		route: "/system/metrics?range=1h&q=component%3Aloco-controller",
	});
	const cpu = page.getByRole("region", { name: "CPU vs limit", exact: true });
	await expect.poll(() => cpu.element().querySelectorAll(".recharts-line-curve").length).toBe(3);
	const count = api.requests(ObservabilityAdminService, "queryMetrics").length;
	hold = true;
	await vi.advanceTimersByTimeAsync(60_000);
	await expect
		.poll(() => api.requests(ObservabilityAdminService, "queryMetrics").length)
		.toBeGreaterThanOrEqual(count * 2);
	await expect.poll(() => cpu.element().querySelectorAll(".recharts-line-curve").length).toBe(3);
	const ends = api
		.requests(ObservabilityAdminService, "queryMetrics")
		.slice(count)
		.map((request) => `${String(request.params!.endTime?.seconds)}/${String(request.params!.endTime?.nanos)}`);
	expect(new Set(ends).size).toBe(1);
	refreshed.release(response);
});
