import { expect, test } from "bun:test";
import { create } from "@bufbuild/protobuf";
import { MetricGroup, MetricSeriesSchema } from "@gen/loco/observability/v1/observability_pb";

import { lineColor, namedSeries, scopes, visibleGroups, type SystemScope } from "./system-metrics";

const token = (key: string, value: string, neg = false) => ({ key, value, neg });

test("a component term keeps the groups that match it and drops the collectors", () => {
	expect(visibleGroups([]).map((g) => g.key)).toEqual([
		"api",
		"obs-proxy",
		"ui",
		"controller",
		"build-controller",
		"agents",
		"stores",
		"clusters",
	]);
	expect(visibleGroups([token("component", "loco-api")]).map((g) => g.key)).toEqual(["api", "stores"]);
	expect(visibleGroups([token("component", "loco-*")]).map((g) => g.key)).toEqual([
		"api",
		"obs-proxy",
		"ui",
		"controller",
		"build-controller",
		"agents",
		"stores",
	]);
});

test("each cluster named sends its own request, and named regions keep their own lines", () => {
	expect(scopes([], [])).toEqual([{ attributes: {}, regions: [], byRegion: false }]);
	expect(scopes([token("cluster", "us-ca-1"), token("cluster", "de-he-1")], []).map((s) => s.attributes)).toEqual([
		{ cluster: "us-ca-1" },
		{ cluster: "de-he-1" },
	]);
	expect(scopes([token("cluster", "us-ca-1"), token("region", "us-ca")], [])).toEqual([
		{ attributes: { cluster: "us-ca-1" }, regions: ["us-ca"], byRegion: true },
	]);
});

test("an excluded region drops from the regions named or known, and excluding every region sends nothing", () => {
	const known = ["de-he-1", "us-ca-1", "us-tx-1"];
	expect(scopes([token("region", "us-ca-1", true)], known).map((s) => s.regions)).toEqual([["de-he-1", "us-tx-1"]]);
	expect(
		scopes([token("region", "us-ca-1"), token("region", "us-tx-1"), token("region", "us-tx-1", true)], known).map(
			(s) => s.regions,
		),
	).toEqual([["us-ca-1"]]);
	expect(scopes([token("region", "*", true)], known)).toEqual([]);
});

const series = (labels: Record<string, string>, rest = false) => create(MetricSeriesSchema, { labels, rest });
const fleet: SystemScope = { attributes: {}, regions: [], byRegion: false };
const names = new Map([
	["7f3c", "us-ca-1"],
	["9a1b", "de-he-1"],
]);
const lineNames = (
	results: { scope: SystemScope; series: ReturnType<typeof series>[] }[],
	split: MetricGroup.CLUSTER | MetricGroup.POD,
) => namedSeries(results, split, names).map((l) => l.name);

test("cluster lines take the cluster's name, the control plane and missing IDs their own, and the rest goes last", () => {
	expect(
		lineNames(
			[
				{
					scope: fleet,
					series: [
						series({}, true),
						series({ "loco.cluster.id": "7f3c" }),
						series({ "loco.cluster.id": "control-plane" }),
						series({ "loco.cluster.id": "5e5e" }),
						series({ "loco.cluster.id": "" }),
					],
				},
			],
			MetricGroup.CLUSTER,
		),
	).toEqual(["5e5e", "Control plane", "Unknown cluster", "us-ca-1", "Other clusters"]);
});

test("pod lines name their cluster, and each cluster named keeps its own rest", () => {
	const scope = (cluster: string): SystemScope => ({ attributes: { cluster }, regions: [], byRegion: false });
	const pod = (cluster: string, name: string) => series({ "loco.cluster.id": cluster, "loco.replica": name });
	const lines = lineNames(
		[
			{ scope: scope("7f3c"), series: [pod("7f3c", "loco-controller-a"), pod("7f3c", ""), series({}, true)] },
			{ scope: scope("9a1b"), series: [pod("9a1b", "loco-controller-a"), series({}, true)] },
		],
		MetricGroup.POD,
	);
	expect(lines).toEqual([
		"de-he-1 · loco-controller-a",
		"us-ca-1 · loco-controller-a",
		"us-ca-1 · Unknown pod",
		"Other pods · de-he-1",
		"Other pods · us-ca-1",
	]);
});

test("regions named keep a line per region, the rest included", () => {
	const regional: SystemScope = { attributes: {}, regions: ["us-ca", "de-he"], byRegion: true };
	const lines = lineNames(
		[
			{
				scope: regional,
				series: [
					series({ "loco.cluster.id": "7f3c", "loco.region": "us-ca" }),
					series({ "loco.region": "us-ca" }, true),
					series({ "loco.region": "de-he" }, true),
				],
			},
		],
		MetricGroup.CLUSTER,
	);
	expect(lines).toEqual(["us-ca-1 · us-ca", "Other clusters · de-he", "Other clusters · us-ca"]);
});

test("clusters that share a name keep separate lines", () => {
	const lines = namedSeries(
		[{ scope: fleet, series: [series({ "loco.cluster.id": "a1" }), series({ "loco.cluster.id": "b2" })] }],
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
		namedSeries([{ scope: fleet, series: order }], MetricGroup.CLUSTER, names).map((l) => lineColor(l.key));
	const cluster = series({ "loco.cluster.id": "7f3c" });
	const rest = series({}, true);
	expect(keysOf([cluster, rest])).toEqual(keysOf([rest, cluster]));
});
