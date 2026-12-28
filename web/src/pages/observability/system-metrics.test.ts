import { expect, test } from "bun:test";
import { create } from "@bufbuild/protobuf";
import { MetricGroup, MetricSeriesSchema } from "@gen/loco/observability/v1/observability_pb";

import { lineColor, namedSeries, type SystemScope } from "./system-metrics";

const series = (labels: Record<string, string>, rest = false) => create(MetricSeriesSchema, { labels, rest });
const fleet: SystemScope = { attributes: {}, query: "", byRegion: false };
const names = new Map([
	["7f3c", "us-ca-1"],
	["9a1b", "de-he-1"],
]);
const lineNames = (lines: ReturnType<typeof series>[], split: MetricGroup.CLUSTER | MetricGroup.POD, scope = fleet) =>
	namedSeries(lines, scope, split, names).map((l) => l.name);

test("cluster lines take the cluster's name, the control plane and missing IDs their own, and the rest goes last", () => {
	expect(
		lineNames(
			[
				series({}, true),
				series({ "loco.cluster.id": "7f3c" }),
				series({ "loco.cluster.id": "control-plane" }),
				series({ "loco.cluster.id": "5e5e" }),
				series({ "loco.cluster.id": "" }),
			],
			MetricGroup.CLUSTER,
		),
	).toEqual(["5e5e", "Control plane", "Unknown cluster", "us-ca-1", "Other clusters"]);
});

test("pod lines name their cluster, and the rest names the page's cluster", () => {
	const pod = (cluster: string, name: string) => series({ "loco.cluster.id": cluster, "loco.replica": name });
	const pods = [pod("7f3c", "loco-controller-a"), pod("7f3c", ""), pod("9a1b", "loco-controller-a"), series({}, true)];
	expect(lineNames(pods, MetricGroup.POD)).toEqual([
		"de-he-1 · loco-controller-a",
		"us-ca-1 · loco-controller-a",
		"us-ca-1 · Unknown pod",
		"Other pods",
	]);
	const page: SystemScope = { attributes: { cluster: "7f3c" }, query: "", byRegion: false };
	expect(lineNames([series({}, true)], MetricGroup.POD, page)).toEqual(["Other pods · us-ca-1"]);
});

test("regional lines name their region, the rest included", () => {
	const lines = lineNames(
		[
			series({ "loco.cluster.id": "7f3c", "loco.region": "us-ca" }),
			series({ "loco.region": "us-ca" }, true),
			series({ "loco.region": "de-he" }, true),
		],
		MetricGroup.CLUSTER,
		{ attributes: {}, query: "region:us-ca", byRegion: true },
	);
	expect(lines).toEqual(["us-ca-1 · us-ca", "Other clusters · de-he", "Other clusters · us-ca"]);
});

test("clusters that share a name keep separate lines", () => {
	const lines = namedSeries(
		[series({ "loco.cluster.id": "a1" }), series({ "loco.cluster.id": "b2" })],
		fleet,
		MetricGroup.CLUSTER,
		new Map([
			["a1", "edge"],
			["b2", "edge"],
		]),
	);
	expect(lines.map((l) => l.name)).toEqual(["edge", "edge"]);
	expect(new Set(lines.map((l) => l.key)).size).toBe(2);
});

test("a line's colour follows its key, not its position", () => {
	const keysOf = (order: ReturnType<typeof series>[]) =>
		namedSeries(order, fleet, MetricGroup.CLUSTER, names).map((l) => lineColor(l.key));
	const cluster = series({ "loco.cluster.id": "7f3c" });
	const rest = series({}, true);
	expect(keysOf([cluster, rest])).toEqual(keysOf([rest, cluster]));
});
