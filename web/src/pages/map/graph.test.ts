import { create } from "@bufbuild/protobuf";
import {
	RegionTargetSchema,
	ResourceOutputsSchema,
	ResourceSchema,
	ResourceType,
	VariableReferenceSchema,
} from "@gen/loco/resource/v1/resource_pb";
import { describe, expect, test } from "bun:test";

import { buildGraph, matchesFilter, unresolvedRegions } from "./graph";
import { nodeStatus } from "./node-kind";

const service = (slug: string, regions: string[], environmentId = "env-1") =>
	create(ResourceSchema, {
		id: `id-${slug}`,
		slug,
		name: slug,
		type: ResourceType.SERVICE,
		environments: [
			{
				environmentId,
				spec: {
					spec: {
						case: "service",
						value: { regions: Object.fromEntries(regions.map((region) => [region, { enabled: true }])) },
					},
				},
			},
		],
	});

const node = (regions: string[]) => ({ id: "id", resource: service("any", regions), regions });
const reads = (key: string) => [create(VariableReferenceSchema, { variable: "V", key })];

describe("unresolvedRegions", () => {
	test("names the caller's region the target is missing from", () => {
		const missing = unresolvedRegions(node(["eu", "us"]), node(["us"]), reads("PRIVATE_URL"));
		expect(missing).toEqual(["eu"]);
		expect(unresolvedRegions(node(["eu"]), node(["us"]), reads("PRIVATE_HOST"))).toEqual(["eu"]);
	});

	test("lets a public address cross regions", () => {
		expect(unresolvedRegions(node(["eu"]), node(["us"]), reads("PUBLIC_URL"))).toEqual([]);
	});

	test("lets a bucket's endpoint cross regions", () => {
		expect(unresolvedRegions(node(["eu"]), node(["us"]), reads("S3_ENDPOINT"))).toEqual([]);
	});

	test("finds nothing in one region", () => {
		expect(unresolvedRegions(node(["us"]), node(["us"]), reads("PRIVATE_URL"))).toEqual([]);
	});
});

describe("buildGraph", () => {
	const usedBy = (slug: string) => ({
		resourceSlug: slug,
		references: [{ variable: "API_URL", key: "PRIVATE_URL" }],
	});

	test("draws a line from the caller to what it reads", () => {
		const outputs = [create(ResourceOutputsSchema, { resourceSlug: "api", usedBy: [usedBy("web")] })];
		const graph = buildGraph([service("web", ["us"]), service("api", ["us"])], outputs, "env-1");
		expect(graph.edges.map((e) => [e.from, e.to, e.unresolved])).toEqual([["id-web", "id-api", []]]);
	});

	test("leaves out a line with an end the caller cannot read", () => {
		const outputs = [create(ResourceOutputsSchema, { resourceSlug: "api", usedBy: [usedBy("hidden")] })];
		expect(buildGraph([service("api", ["us"])], outputs, "env-1").edges).toEqual([]);
	});

	test("counts a region the target has switched off as missing", () => {
		const api = service("api", ["us"]);
		const spec = api.environments[0]!.spec!.spec;
		if (spec.case !== "service") throw new Error("expected a service");
		spec.value.regions["eu"] = create(RegionTargetSchema, { enabled: false });
		const outputs = [create(ResourceOutputsSchema, { resourceSlug: "api", usedBy: [usedBy("web")] })];
		const graph = buildGraph([service("web", ["eu", "us"]), api], outputs, "env-1");
		expect(graph.edges[0]?.unresolved).toEqual(["eu"]);
	});

	test("keeps a resource of another environment only while a line reaches it", () => {
		const resources = [service("web", ["us"]), service("api", ["us"], "env-2")];
		expect(buildGraph(resources, [], "env-1").nodes.map((n) => n.id)).toEqual(["id-web"]);
		const outputs = [create(ResourceOutputsSchema, { resourceSlug: "api", usedBy: [usedBy("web")] })];
		const graph = buildGraph(resources, outputs, "env-1");
		expect(graph.nodes.map((n) => n.id)).toEqual(["id-api", "id-web"]);
		expect(graph.edges[0]?.unresolved).toEqual(["us"]);
	});
});

test("matchesFilter reads the name, the type and the region", () => {
	const web = { id: "w", resource: service("web", ["us"]), regions: ["us"] };
	expect(matchesFilter(web, "Service", "serv", "")).toBe(true);
	expect(matchesFilter(web, "Service", "api", "")).toBe(false);
	expect(matchesFilter(web, "Service", "", "eu")).toBe(false);
});

test("nodeStatus gives a job its schedule state and a bucket none", () => {
	const of = (type: ResourceType) => ({
		id: "n",
		resource: create(ResourceSchema, { id: "n", type }),
		regions: [],
	});
	expect(nodeStatus(of(ResourceType.JOB), "env-1")?.label).toBe("Manual");
	expect(nodeStatus(of(ResourceType.BUCKET), "env-1")).toBeUndefined();
	expect(nodeStatus(of(ResourceType.SERVICE), "env-1")?.label).toBe("Not deployed");
});
