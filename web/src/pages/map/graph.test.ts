import { create } from "@bufbuild/protobuf";
import {
	AttachedVolumeSchema,
	RegionTargetSchema,
	ResourceOutputsSchema,
	ResourceSchema,
	ResourceType,
	VariableReferenceSchema,
} from "@gen/loco/resource/v1/resource_pb";
import { describe, expect, test } from "bun:test";

import { buildGraph, matchesFilter, spareVolumes, unresolvedRegions } from "./graph";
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

	test("finds nothing in one region", () => {
		expect(unresolvedRegions(node(["us"]), node(["us"]), reads("PRIVATE_URL"))).toEqual([]);
	});
});

describe("buildGraph", () => {
	const usedBy = (slug: string) => ({
		resourceSlug: slug,
		references: [{ variable: "API_URL", key: "PRIVATE_URL" }],
	});

	const volume = (name: string, holder?: string) =>
		create(ResourceSchema, {
			id: `id-${name}`,
			slug: name,
			name,
			type: ResourceType.VOLUME,
			environments: [
				{
					environmentId: "env-1",
					spec: { spec: { case: "volume", value: { region: "us", sizeGib: 10 } } },
					volume: holder === undefined ? {} : { usedBy: { resourceId: holder } },
				},
			],
		});
	const mounting = (slug: string, mounted: string) => {
		const resource = service(slug, ["us"]);
		resource.environments[0]!.attachedVolume = create(AttachedVolumeSchema, {
			volumeId: `id-${mounted}`,
			volumeName: mounted,
		});
		return resource;
	};

	test("docks an attached volume under its service and gives it no box", () => {
		const graph = buildGraph([mounting("web", "pgdata"), volume("pgdata", "id-web")], [], "env-1");
		expect(graph.nodes.map((n) => [n.id, n.volume?.volumeName])).toEqual([["id-web", "pgdata"]]);
		expect(graph.edges).toEqual([]);
	});

	test("shelves the volumes nothing has attached, by name", () => {
		const resources = [
			mounting("web", "docked"),
			volume("docked", "id-web"),
			volume("held-elsewhere", "id-unlisted"),
			volume("scratch-10"),
			volume("scratch-2"),
			// Detached from web, whose older version still runs with it.
			volume("old", "id-web"),
		];
		expect(spareVolumes(resources, "env-1").map((r) => r.name)).toEqual(["old", "scratch-2", "scratch-10"]);
	});

	test("draws a line from the caller to what it reads", () => {
		const outputs = [create(ResourceOutputsSchema, { resourceSlug: "api", usedBy: [usedBy("web")] })];
		const graph = buildGraph([service("web", ["us"]), service("api", ["us"])], outputs, "env-1");
		expect(graph.edges).toMatchObject([{ from: "id-web", to: "id-api", unresolved: [] }]);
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
		expect(graph.edges[0]).toMatchObject({ unresolved: ["eu"] });
	});

	test("keeps a resource of another environment only while a line reaches it", () => {
		const resources = [service("web", ["us"]), service("api", ["us"], "env-2")];
		expect(buildGraph(resources, [], "env-1").nodes.map((n) => n.id)).toEqual(["id-web"]);
		const outputs = [create(ResourceOutputsSchema, { resourceSlug: "api", usedBy: [usedBy("web")] })];
		const graph = buildGraph(resources, outputs, "env-1");
		expect(graph.nodes.map((n) => n.id)).toEqual(["id-api", "id-web"]);
		expect(graph.edges[0]).toMatchObject({ unresolved: ["us"] });
	});
});

test("matchesFilter reads the name, the type and the region", () => {
	const web = { id: "w", resource: service("web", ["us"]), regions: ["us"] };
	expect(matchesFilter(web, "Service", "serv", [])).toBe(true);
	expect(matchesFilter(web, "Service", "api", [])).toBe(false);
	expect(matchesFilter(web, "Service", "", ["eu"])).toBe(false);
	expect(matchesFilter(web, "Service", "", ["eu", "us"])).toBe(true);
});

test("nodeStatus gives a resource with no status in the environment none", () => {
	const of = (type: ResourceType) => create(ResourceSchema, { id: "n", type });
	expect(nodeStatus(of(ResourceType.JOB), "env-1")).toBeUndefined();
	expect(nodeStatus(of(ResourceType.SERVICE), "env-1")).toBeUndefined();
});
