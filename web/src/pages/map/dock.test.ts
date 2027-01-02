import { create } from "@bufbuild/protobuf";
import { AttachedVolumeSchema, ResourceSchema, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { describe, expect, test } from "bun:test";

import { attachChange, verdict } from "./dock";

const service = (slug: string, regions: string[]) =>
	create(ResourceSchema, {
		id: `id-${slug}`,
		name: slug,
		type: ResourceType.SERVICE,
		environments: [
			{
				environmentId: "env-1",
				spec: {
					spec: {
						case: "service",
						value: { regions: Object.fromEntries(regions.map((region) => [region, { enabled: true }])) },
					},
				},
			},
		],
	});

const volume = create(ResourceSchema, {
	id: "id-pgdata",
	name: "pgdata",
	type: ResourceType.VOLUME,
	environments: [{ environmentId: "env-1", spec: { spec: { case: "volume", value: { region: "us" } } } }],
});

const node = (resource: ReturnType<typeof service>) => ({ id: resource.id, resource, regions: [] });
const spare = { volume, holder: undefined };
const says = (regions: string[]) => verdict(node(service("web", regions)), spare, "env-1");

describe("verdict", () => {
	test("offers a service that runs in the volume's region, or nowhere", () => {
		expect(says(["us"])).toEqual({ allowed: true, label: "Attach to web" });
		expect(says(["eu", "us"])?.allowed).toBe(true);
		expect(says([])?.allowed).toBe(true);
	});

	test("refuses one that runs only elsewhere", () => {
		expect(says(["eu"])).toEqual({ allowed: false, label: "Other region" });
	});

	test("refuses one that has a volume or is set by loco.yaml", () => {
		const taken = node(service("web", ["us"]));
		const other = create(AttachedVolumeSchema, { volumeId: "id-other" });
		expect(verdict({ ...taken, volume: other }, spare, "env-1")?.label).toBe("Has a volume");
		const managed = service("web", ["us"]);
		managed.partial = "web";
		expect(verdict(node(managed), spare, "env-1")?.label).toBe("Set in loco.yaml");
	});

	test("asks for a detach before a docked volume moves", () => {
		const holder = node(service("web", ["us"]));
		const docked = { volume, holder };
		expect(verdict(holder, docked, "env-1")?.label).toBe("Docked here");
		expect(verdict(node(service("api", ["us"])), docked, "env-1")).toEqual({
			allowed: false,
			label: "Detach it first",
		});
	});
});

describe("attachChange", () => {
	const defaults = { minReplicas: 1, maxReplicas: 1 };
	const change = (regions: string[]) => attachChange(service("web", regions), volume, "env-1", defaults);

	test("moves a service into the volume's region alone", () => {
		expect(change(["eu", "us"])).toMatchObject({ moveTo: "us", leaves: ["eu"], stopped: false });
	});

	test("saves only the volume where the settings fit", () => {
		expect(change(["us"])).toMatchObject({ moveTo: undefined, leaves: [] });
		expect(change([])).toMatchObject({ moveTo: undefined, stopped: true });
	});
});
