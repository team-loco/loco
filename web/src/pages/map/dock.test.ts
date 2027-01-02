import { create } from "@bufbuild/protobuf";
import {
	AttachedVolumeSchema,
	ResourceSchema,
	ResourceType,
	VolumeStateSchema,
} from "@gen/loco/resource/v1/resource_pb";
import { describe, expect, test } from "bun:test";

import { detachVerdict, verdict } from "./dock";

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
const writes = () => true;
const says = (regions: string[]) => verdict(node(service("web", regions)), spare, "env-1", writes);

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
		expect(verdict({ ...taken, volume: other }, spare, "env-1", writes)?.label).toBe("Has a volume");
		const managed = service("web", ["us"]);
		managed.partial = "web";
		expect(verdict(node(managed), spare, "env-1", writes)?.label).toBe("Set in loco.yaml");
	});

	test("asks for a detach before a docked volume moves", () => {
		const holder = node(service("web", ["us"]));
		const docked = { volume, holder };
		expect(verdict(holder, docked, "env-1", writes)?.label).toBe("Docked here");
		expect(verdict(node(service("api", ["us"])), docked, "env-1", writes)).toEqual({
			allowed: false,
			label: "Detach it first",
		});
	});

	test("takes a volume back onto the service whose old version still runs with it", () => {
		const running = create(ResourceSchema, {
			...volume,
			environments: [
				{
					...volume.environments[0]!,
					volume: create(VolumeStateSchema, { usedBy: { resourceId: "id-web", resourceName: "web" } }),
				},
			],
		});
		const held = { volume: running, holder: undefined };
		expect(verdict(node(service("web", ["us"])), held, "env-1", writes)?.allowed).toBe(true);
		expect(verdict(node(service("api", ["us"])), held, "env-1", writes)?.label).toBe("web still runs with it");
	});

	test("needs write access to the service and to the volume", () => {
		const web = node(service("web", ["us"]));
		for (const denied of ["id-web", "id-pgdata"]) {
			const allowed = verdict(web, spare, "env-1", (id) => id !== denied);
			expect(allowed?.label).toBe("No write access");
		}
	});
});

describe("detachVerdict", () => {
	test("refuses a holder set by loco.yaml or one the caller can't change", () => {
		const web = service("web", ["us"]);
		expect(detachVerdict(node(web), writes).allowed).toBe(true);
		expect(detachVerdict(node(web), () => false).label).toBe("No write access to web");
		web.partial = "web";
		expect(detachVerdict(node(web), writes).label).toBe("Set in loco.yaml");
	});
});
