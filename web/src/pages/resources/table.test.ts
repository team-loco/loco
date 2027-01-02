import { createElement } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { useTable, type ColumnSort } from "@tanstack/react-table";
import { dataTableFeatures, sortOptions, type DataTableInstance } from "@/components/design/DataTable";
import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { describe, expect, test } from "bun:test";
import { createLoader, createSerializer } from "nuqs";
import { DeploymentSchema, type Deployment } from "@gen/loco/deployment/v1/deployment_pb";
import { EnvironmentSchema } from "@gen/loco/environment/v1/environment_pb";
import {
	ResourceFacetsSchema,
	ResourceSchema,
	ResourceStatus,
	ResourceType,
	type Resource,
} from "@gen/loco/resource/v1/resource_pb";

import type { DraftEdits, ServiceDraft } from "@/lib/drafts";

import { resourceColumns } from "./columns";
import { columnVisibilityParser } from "@/components/design/column-visibility";

import {
	ALL,
	buildRows,
	DEFAULT_PLACEHOLDER_ROWS,
	FILTER_URL_KEYS,
	draftRows,
	linkEnvironment,
	placeholderRows,
	replicasLabel,
	tableParsers,
	type ListRow,
	typeOptions,
} from "./table";

function withTable<R>(rows: ListRow[], sorting: ColumnSort, read: (table: DataTableInstance<ListRow>) => R): R {
	let result: R | undefined;
	function Rows() {
		const table = useTable({
			...sortOptions,
			features: dataTableFeatures,
			columns,
			data: rows,
			state: { sorting: [sorting], pagination: { pageIndex: 0, pageSize: Math.max(1, rows.length) } },
		});
		result = read(table);
		return null;
	}
	renderToStaticMarkup(createElement(Rows));
	if (result === undefined) throw new Error("table did not render");
	return result;
}

const prod = create(EnvironmentSchema, { id: "e-prod", slug: "production" });
const staging = create(EnvironmentSchema, { id: "e-stg", slug: "staging" });
const envs = [prod, staging];
const columns = resourceColumns();

interface RegionSeed {
	region: string;
	ready: number;
	desired: number;
	deploymentId?: string;
	message?: string;
}

function resource(
	name: string,
	envStatuses: { env: string; status: ResourceStatus; regions: RegionSeed[] }[] = [],
	patch: { description?: string; domain?: string; cpu?: string; memory?: string; createdMs?: number } = {},
): Resource {
	return create(ResourceSchema, {
		id: name,
		slug: name,
		name: name,
		description: patch.description ?? "",
		domains:
			patch.domain === undefined ? [] : envs.map((env) => ({ domain: patch.domain ?? "", environmentId: env.id })),
		createdAt: timestampFromMs(patch.createdMs ?? 0),
		environments: envs.map((env) => ({
			environmentId: env.id,
			spec: {
				spec: {
					case: "service" as const,
					value: {
						regions: {
							"us-va-1": {
								enabled: true,
								cpu: patch.cpu ?? "500m",
								memory: patch.memory ?? "1Gi",
								minReplicas: 1,
								maxReplicas: 3,
							},
						},
					},
				},
			},
		})),

		environmentStatuses: envStatuses.map((e) => ({
			environmentId: e.env,
			status: e.status,
			regions: e.regions.map((r) => ({
				region: r.region,
				status: e.status,
				readyReplicas: r.ready,
				desiredReplicas: r.desired,
				deploymentId: r.deploymentId ?? "",
				message: r.message,
			})),
		})),
	});
}

function deployment(id: string, env: string, image: string, createdMs: number): Deployment {
	return create(DeploymentSchema, {
		id,
		environmentId: env,
		createdAt: timestampFromMs(createdMs),
		startedAt: timestampFromMs(createdMs + 500),
		spec: { spec: { case: "service" as const, value: { build: { image } } } },
	});
}

function draft(name: string, edits: DraftEdits = {}): ServiceDraft {
	return { type: "service", id: `d-${name}`, name, slug: name, image: `ghcr.io/acme/${name}:1.2`, createdMs: 5, edits };
}

describe("buildRows", () => {
	test("each environment cell sums replicas and takes the version of its active deployment", () => {
		const api = resource("api", [
			{
				env: "e-prod",
				status: ResourceStatus.DEGRADED,
				regions: [
					{ region: "us-va-1", ready: 1, desired: 2, deploymentId: "d2", message: "Back-off restarting" },
					{ region: "us-ca-1", ready: 1, desired: 1, deploymentId: "d2" },
				],
			},
		]);
		const deps = [
			deployment("d1", "e-prod", "ghcr.io/acme/api:v1", 1000),
			deployment("d2", "e-prod", "ghcr.io/acme/api:v2", 2000),
			deployment("d3", "e-stg", "ghcr.io/acme/api:v3", 3000),
		];
		const [row] = buildRows([api], [deps], envs, undefined);
		const cell = row?.cells.get("e-prod");
		if (cell === undefined) throw new Error("no production cell");
		expect(cell.image).toBe("ghcr.io/acme/api:v2");
		expect(cell.deployedMs).toBe(2500);
		expect(cell.note).toBe("Back-off restarting");
		expect(row?.cells.has("e-stg")).toBe(false);
		expect(row?.image).toBe("ghcr.io/acme/api:v3");
		expect(row === undefined ? null : replicasLabel(row)).toBe("1–3");
	});

	test("replicas follow the active environment's running deployment", () => {
		const api = resource("api", [
			{
				env: "e-prod",
				status: ResourceStatus.HEALTHY,
				regions: [{ region: "us-va-1", ready: 2, desired: 2, deploymentId: "d1" }],
			},
		]);
		const scaled = create(DeploymentSchema, {
			id: "d1",
			environmentId: "e-prod",
			spec: {
				spec: {
					case: "service" as const,
					value: { regions: { "us-va-1": { cpu: "500m", memory: "512Mi", minReplicas: 2, maxReplicas: 2 } } },
				},
			},
		});
		const [inProd] = buildRows([api], [[scaled]], envs, "e-prod");
		expect(inProd === undefined ? null : replicasLabel(inProd)).toBe("2");
		const [inStaging] = buildRows([api], [[scaled]], envs, "e-stg");
		expect(inStaging === undefined ? null : replicasLabel(inStaging)).toBe("1–3");
	});
});

describe("bucket rows", () => {
	const bucket = create(ResourceSchema, {
		id: "uploads",
		name: "uploads",
		type: ResourceType.BUCKET,
		domains: [{ domain: "uploads.onloco.app", environmentId: "e-prod" }],
		environments: [{ environmentId: "e-prod", spec: { spec: { case: "bucket", value: { region: "us-east-1" } } } }],
		environmentStatuses: [{ environmentId: "e-prod", status: ResourceStatus.HEALTHY, regions: [{ region: "x" }] }],
	});

	test("a bucket's cell carries its configured region and its row has no address", () => {
		const [row] = buildRows([bucket], [[]], envs, "e-prod");
		expect(row?.cells.get("e-prod")?.storageRegion).toBe("us-east-1");
		expect(row?.cells.get("e-prod")?.regions).toEqual(["us-east-1"]);
		expect(row?.address).toBeNull();
		expect(row?.replicas).toBeNull();
	});
});

describe("sort", () => {
	const rows = buildRows([resource("a"), resource("b")], [[], []], envs, undefined);

	test("created sorts descending on the first click and every other column ascending", () => {
		const first = withTable(rows, { id: "name", desc: false }, (table) =>
			table
				.getAllLeafColumns()
				.filter((column) => column.getCanSort())
				.map((column) => [column.id, column.getFirstSortDir()]),
		);
		expect(Object.fromEntries(first)).toEqual({
			status: "asc",
			name: "asc",
			regions: "asc",
			replicas: "desc",
			deploy: "desc",
			created: "desc",
		});
	});
});

describe("draft rows", () => {
	const sizing = { cpu: "500m", memory: "1Gi", minReplicas: 1, cpuTarget: 65 };
	const drafts = draftRows([draft("web", { cpu: "2", replicas: 3 }), draft("api")], "e-prod", sizing, "", []);

	test("take sizing from the draft's edits, then the service defaults", () => {
		const [web, api] = drafts;
		expect(web?.replicas).toEqual({ min: 3, max: 3 });
		expect(api?.replicas).toEqual({ min: 1, max: 1 });
		expect(draftRows([draft("x")], "e-prod", undefined, "", [])[0]?.replicas).toBeNull();
		expect(api?.image).toBe("ghcr.io/acme/api");
	});
});

describe("linkEnvironment", () => {
	const [row] = buildRows(
		[
			resource("api", [
				{ env: "e-stg", status: ResourceStatus.HEALTHY, regions: [{ region: "r", ready: 1, desired: 1 }] },
			]),
		],
		[[]],
		envs,
		undefined,
	);

	test("prefers the active environment and falls back to one the resource runs in", () => {
		if (row === undefined) throw new Error("no row");
		expect(linkEnvironment(row, envs, prod)?.slug).toBe("staging");
		expect(linkEnvironment(row, envs, staging)?.slug).toBe("staging");
	});
});

describe("URL state", () => {
	const shown = {
		status: true,
		version: true,
		regions: true,
		"reserved-cpu": false,
		"reserved-memory": false,
		replicas: false,
		traffic: true,
		deploy: true,
		cost: false,
		address: false,
		image: false,
		created: false,
	};
	const parsers = { ...tableParsers(columns), cols: columnVisibilityParser(columns) };
	const load = createLoader(parsers, { urlKeys: FILTER_URL_KEYS });
	const serialize = createSerializer(parsers, { urlKeys: FILTER_URL_KEYS });

	test("defaults leave the URL alone and keep unrelated params", () => {
		const state = load("?env=staging");
		expect(state.sort).toEqual({ id: "status", desc: false });
		expect(state.cols).toEqual(shown);
		expect(serialize("?env=staging", state)).toBe("?env=staging");
	});

	test("round-trips filters, sort, each group's page and the services columns", () => {
		const state = {
			query: "api",
			status: "degraded",
			region: "us-va-1",
			type: "job",
			sort: { id: "created", desc: true },
			page: ["t1", "t2"],
			jobPage: ["j1"],
			bucketPage: ["b1"],
			volumePage: ["v1"],
			cols: { ...shown, version: false, replicas: true, image: true },
		};
		const written = serialize(state);
		expect(new URLSearchParams(written).get("cols")).toBe("status,regions,replicas,traffic,deploy,image");
		expect(load(written)).toEqual(state);
	});

	test("ignores values the table cannot show", () => {
		const state = load("?status=bogus&sort=image.asc&cols=nope,size");
		expect(state.status).toBe(ALL);
		expect(state.sort.id).toBe("status");
		expect(state.page).toEqual([]);
		expect(Object.entries(state.cols).filter(([, on]) => on)).toEqual([]);
	});

	test("an empty column list hides every optional column", () => {
		const { cols } = load("?cols=");
		expect(Object.values(cols).some((on) => on)).toBe(false);
	});
});

describe("placeholderRows", () => {
	const facets = create(ResourceFacetsSchema, { types: [{ type: ResourceType.SERVICE, count: 40 }] });

	test("a type the facets count none of holds no rows", () => {
		expect(placeholderRows(facets, "job", 10)).toBe(0);
		expect(placeholderRows(facets, "bucket", 10)).toBe(0);
	});

	test("a counted type holds its count up to the page size", () => {
		expect(placeholderRows(facets, "service", 25)).toBe(25);
		expect(
			placeholderRows(create(ResourceFacetsSchema, { types: [{ type: ResourceType.JOB, count: 3 }] }), "job", 10),
		).toBe(3);
	});

	test("rows the view leaves out hold no placeholder", () => {
		const volumes = create(ResourceFacetsSchema, { types: [{ type: ResourceType.VOLUME, count: 3 }] });
		expect(placeholderRows(volumes, "volume", 10, 2)).toBe(1);
	});

	test("before the facets load only services hold rows", () => {
		expect(placeholderRows(undefined, "job", 10)).toBe(0);
		expect(placeholderRows(undefined, "service", 25)).toBe(DEFAULT_PLACEHOLDER_ROWS);
	});
});

test("All types counts no volume that is in use", () => {
	const facets = create(ResourceFacetsSchema, {
		types: [
			{ type: ResourceType.SERVICE, count: 4 },
			{ type: ResourceType.VOLUME, count: 3 },
		],
		attachedVolumes: 2,
	});
	const counts = new Map(typeOptions(facets).map((option) => [option.value, option.count]));
	expect(counts.get("all")).toBe(5);
	expect(counts.get("volume")).toBe(3);
});
