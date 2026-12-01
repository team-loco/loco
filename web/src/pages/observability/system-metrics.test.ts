import { expect, test } from "bun:test";
import { create } from "@bufbuild/protobuf";
import { MetricGroup, MetricSeriesSchema } from "@gen/loco/observability/v1/observability_pb";

import { namedSeries, scopes, visibleGroups } from "./system-metrics";

const token = (key: string, value: string, neg = false) => ({ key, value, neg });

test("a component term keeps the groups that match it and drops the collectors", () => {
	expect(visibleGroups([]).map((g) => g.key)).toEqual(["api", "controller", "build-controller", "clusters"]);
	expect(visibleGroups([token("component", "loco-api")]).map((g) => g.key)).toEqual(["api"]);
	expect(visibleGroups([token("component", "loco-*")]).map((g) => g.key)).toEqual([
		"api",
		"controller",
		"build-controller",
	]);
});

test("each cluster named sends its own request, narrowed to the regions kept", () => {
	expect(scopes([], [])).toEqual([{ attributes: {}, regions: [] }]);
	expect(scopes([token("cluster", "us-ca-1"), token("cluster", "de-he-1")], []).map((s) => s.attributes)).toEqual([
		{ cluster: "us-ca-1" },
		{ cluster: "de-he-1" },
	]);
	expect(scopes([token("cluster", "us-ca-1"), token("region", "us-ca")], [])).toEqual([
		{ attributes: { cluster: "us-ca-1" }, regions: ["us-ca"] },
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

test("cluster lines take the cluster's name, the control plane its own, and the rest goes last", () => {
	const names = new Map([["7f3c", "us-ca-1"]]);
	const lines = namedSeries(
		[
			[
				series({}, true),
				series({ "loco.cluster.id": "7f3c" }),
				series({ "loco.cluster.id": "control-plane" }),
				series({ "loco.cluster.id": "9a1b" }),
			],
		],
		MetricGroup.CLUSTER,
		names,
	);
	expect(lines.map((l) => l.name)).toEqual(["9a1b", "Control plane", "us-ca-1", "Other clusters"]);
	expect(new Set(lines.map((l) => l.key)).size).toBe(lines.length);
});

test("pod lines take the pod's name, and each scope keeps its own lines", () => {
	const lines = namedSeries(
		[
			[series({ "k8s.pod.name": "loco-controller-a" }), series({}, true)],
			[series({ "k8s.pod.name": "loco-controller-b" }), series({}, true)],
		],
		MetricGroup.POD,
		new Map(),
	);
	expect(lines.map((l) => l.name)).toEqual(["loco-controller-a", "loco-controller-b", "Other pods", "Other pods"]);
	expect(new Set(lines.map((l) => l.key)).size).toBe(4);
});
