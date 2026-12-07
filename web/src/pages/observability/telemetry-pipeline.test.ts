import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { MetricSeriesSchema } from "@gen/loco/observability/v1/observability_pb";
import { expect, test } from "bun:test";

import { chartQueries, PIPELINE_CHARTS, pipelineLines } from "./telemetry-pipeline";

const chart = (key: string) => {
	const found = PIPELINE_CHARTS.find((c) => c.key === key);
	if (found === undefined) throw new Error(`no chart ${key}`);
	return found;
};

const series = (cluster: string | null, points: [number, number][]) =>
	create(MetricSeriesSchema, {
		labels: cluster === null ? {} : { "loco.cluster.id": cluster },
		rest: cluster === null,
		points: points.map(([t, value]) => ({
			timestamp: timestampFromMs(t),
			value,
		})),
	});

const pod = (cluster: string | null, name: string, points: [number, number][]) => {
	const s = series(cluster, points);
	if (cluster !== null) s.labels["loco.replica"] = name;
	return s;
};

const names = new Map([
	["7f3c", "us-ca-1"],
	["a1", "workers"],
	["b2", "workers"],
]);
const scopes = [{ attributes: {}, regions: [], byRegion: false }];

test("each cluster's line adds up the signals' failures and takes the cluster's name", () => {
	const lines = pipelineLines(
		chart("send-failures"),
		[[[series("7f3c", [[0, 1]]), series("control-plane", [[0, 4]])]], [[series("7f3c", [[0, 2]])]], [[]]],
		scopes,
		names,
	);
	expect(lines.map((l) => [l.name, l.points])).toEqual([
		["Control plane", [{ t: 0, v: 4 }]],
		["us-ca-1", [{ t: 0, v: 3 }]],
	]);
});

test("insert latency shows in milliseconds, and a request refused before it named a cluster has its own line", () => {
	const latency = pipelineLines(chart("insert-latency"), [[[series("7f3c", [[0, 0.25]])]]], scopes, names);
	expect(latency[0]?.points).toEqual([{ t: 0, v: 250 }]);
	const refused = pipelineLines(chart("refused-requests"), [[[series("unauthenticated", [[0, 1]])]]], scopes, names);
	expect(refused.map((l) => l.name)).toEqual(["Unauthenticated sender"]);
});

test("reads whose values add up keep the same clusters", () => {
	for (const adding of PIPELINE_CHARTS.filter((c) => c.metrics.length > 1 && c.capacity === undefined)) {
		const tops = new Set(chartQueries(adding).map((q) => q.top));
		expect(tops.size).toBe(1);
		expect([...tops][0]).toBe(100);
	}
});

test("clusters that share a name keep their own lines", () => {
	const lines = pipelineLines(
		chart("send-failures"),
		[[[series("a1", [[0, 2]]), series("b2", [[0, 3]])]], [[]], [[]]],
		scopes,
		names,
	);
	expect(lines.map((l) => [l.name, l.points])).toEqual([
		["workers", [{ t: 0, v: 2 }]],
		["workers", [{ t: 0, v: 3 }]],
	]);
	expect(new Set(lines.map((l) => l.key)).size).toBe(2);
});

test("queue fill is each cluster's fullest collector against that collector's own capacity", () => {
	const lines = pipelineLines(
		chart("queue-fill"),
		[
			[[pod("7f3c", "gateway", [[0, 1000]]), pod("7f3c", "node", [[0, 0]]), pod("9a1b", "node", [[0, 50]])]],
			[[pod("7f3c", "gateway", [[0, 1000]]), pod("7f3c", "node", [[0, 5000]])]],
		],
		scopes,
		names,
	);
	// 9a1b's pod is outside the capacity read and has no folded capacity to divide by.
	expect(lines.map((l) => [l.name, l.points])).toEqual([
		["9a1b", []],
		["us-ca-1", [{ t: 0, v: 100 }]],
	]);
});

test("folded collectors' queue fill divides by the largest capacity among them", () => {
	const lines = pipelineLines(
		chart("queue-fill"),
		[
			[[pod("7f3c", "node", [[0, 100]]), pod(null, "", [[0, 400]])]],
			[[pod("7f3c", "node", [[0, 5000]]), pod("9a1b", "node", [[0, 1000]]), pod("c0de", "node", [[0, 2000]])]],
		],
		scopes,
		names,
	);
	expect(lines.map((l) => [l.name, l.points])).toEqual([
		["us-ca-1", [{ t: 0, v: 2 }]],
		["Other clusters", [{ t: 0, v: 20 }]],
	]);
});
