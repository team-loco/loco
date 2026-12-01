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

const names = new Map([["7f3c", "us-ca-1"]]);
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

test("queue fill is each cluster's queue as a share of its capacity, or of the folded clusters' largest", () => {
	const lines = pipelineLines(
		chart("queue-fill"),
		[
			[
				[
					series("7f3c", [
						[0, 2500],
						[60_000, 100],
					]),
					series("9a1b", [[0, 50]]),
				],
			],
			[[series("7f3c", [[0, 5000]]), series(null, [[0, 1000]])]],
		],
		scopes,
		names,
	);
	expect(lines.map((l) => [l.name, l.points])).toEqual([
		["9a1b", [{ t: 0, v: 5 }]],
		["us-ca-1", [{ t: 0, v: 50 }]],
	]);
});

test("insert latency shows in milliseconds, and a request refused before it named a cluster has its own line", () => {
	const latency = pipelineLines(chart("insert-latency"), [[[series("7f3c", [[0, 0.25]])]]], scopes, names);
	expect(latency[0]?.points).toEqual([{ t: 0, v: 250 }]);
	const refused = pipelineLines(chart("refused-requests"), [[[series("unauthenticated", [[0, 1]])]]], scopes, names);
	expect(refused.map((l) => l.name)).toEqual(["Unauthenticated sender"]);
});

test("the folded clusters' queue fill divides by the largest capacity among them", () => {
	const lines = pipelineLines(
		chart("queue-fill"),
		[
			[[series("7f3c", [[0, 100]]), series(null, [[0, 400]])]],
			[[series("7f3c", [[0, 5000]]), series("9a1b", [[0, 1000]]), series("c0de", [[0, 2000]])]],
		],
		scopes,
		names,
	);
	expect(lines.map((l) => [l.name, l.points])).toEqual([
		["us-ca-1", [{ t: 0, v: 2 }]],
		["Other clusters", [{ t: 0, v: 20 }]],
	]);
});

test("reads whose values add up keep the same clusters", () => {
	for (const adding of PIPELINE_CHARTS.filter((c) => c.metrics.length > 1)) {
		const tops = new Set(chartQueries(adding).map((q) => q.top));
		expect(tops.size).toBe(1);
		expect([...tops][0]).toBe(100);
	}
});
