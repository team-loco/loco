import { describe, expect, test } from "bun:test";

import { changeSummary, firstErrorRow, linkedTarget, searchHits, type RowId } from "./settings-groups";

const summaries: Record<RowId, string> = {
	image: "nginx:1",
	command: "The image's own",
	regions: "us-ca-1",
	scaling: "1 to 3 replicas per region, at 70% CPU",
	size: "0.5 vCPU, 512 Mi per replica",
	net: "Public, on port 8080, web.example",
	health: "Off",
	env: "LOG_LEVEL",
	observability: "SDK environment set by Loco, 100% of traces kept",
	deployment: "Restart on failure, up to 5. Healthy within 300 sec",
};

describe("linkedTarget", () => {
	test("a row opens its group with only that row open", () => {
		expect(linkedTarget("scaling", "")).toEqual({ group: "compute", only: "scaling" });
		expect(linkedTarget("env", "")).toEqual({ group: "env", only: "env" });
	});

	test("a former hash link lands on the same row, and the former source section on Deploy from", () => {
		expect(linkedTarget(null, "#set-health")).toEqual({ group: "network", only: "health" });
		expect(linkedTarget(null, "#set-source")).toEqual({ group: "source", only: "image" });
		expect(linkedTarget(null, "#set-deployment")).toEqual({ group: "rollout", only: "deployment" });
	});

	test("general and danger open their group, and an unknown name opens nothing", () => {
		expect(linkedTarget("danger", "")).toEqual({ group: "danger", only: undefined });
		expect(linkedTarget("nope", "")).toBeUndefined();
	});
});

describe("searchHits", () => {
	test("matches a row by name, summary and group label", () => {
		expect([...searchHits("scal", summaries).rows]).toEqual(["scaling"]);
		expect([...searchHits("512 mi", summaries).rows]).toEqual(["size"]);
		expect([...searchHits("rollout", summaries).rows]).toEqual(["deployment"]);
	});

	test("matches the groups without rows by their words", () => {
		expect([...searchHits("delete", summaries).groups]).toEqual(["danger"]);
		expect([...searchHits("description", summaries).groups]).toEqual(["general"]);
	});

	test("every word of the query must match somewhere", () => {
		expect([...searchHits("delete resource", summaries).groups]).toEqual(["danger"]);
		expect([...searchHits("resource", summaries).groups]).toEqual(["danger"]);
		expect([...searchHits("scaling rollout", summaries).rows]).toEqual([]);
		expect([...searchHits("compute replicas", summaries).rows]).toEqual(["scaling"]);
	});

	test("matches nothing for an unknown word", () => {
		const hits = searchHits("zzz", summaries);
		expect(hits.rows.size + hits.groups.size).toBe(0);
	});
});

describe("changeSummary", () => {
	test("names each group with its changed rows and counts rows and plain fields", () => {
		const summary = changeSummary(new Set(["scaling", "cpu", "memory", "name"] as const));
		expect(summary).toEqual({ text: "Compute: Scaling, Size; General: Name", count: 3 });
	});

	test("is empty when nothing changed", () => {
		expect(changeSummary(new Set())).toEqual({ text: "", count: 0 });
	});
});

describe("firstErrorRow", () => {
	test("finds the first row in group order", () => {
		expect(firstErrorRow(["healthPath", "scaling.us-ca-1"])).toBe("scaling");
		expect(firstErrorRow(["name"])).toBe("general");
		expect(firstErrorRow(["unknown"])).toBeUndefined();
	});
});
