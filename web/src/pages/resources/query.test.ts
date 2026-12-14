import { create } from "@bufbuild/protobuf";
import { describe, expect, test } from "bun:test";
import { ResourceFacetsSchema, ResourceOrder, ResourceStatus } from "@gen/loco/resource/v1/resource_pb";

import type { Draft, ServiceDraft } from "@/lib/drafts";

import { resourcesOrder, shownDrafts, statusCounts, statusInput } from "./query";
import { ALL, DRAFT, NOT_DEPLOYED } from "./table";

function draft(name: string): ServiceDraft {
	return {
		type: "service",
		id: `d-${name}`,
		name,
		slug: name,
		image: `ghcr.io/acme/${name}:1`,
		createdMs: 1,
		edits: {},
	};
}

describe("statusInput", () => {
	test("a status filters by that status, Not deployed by no status, All and Draft by neither", () => {
		expect(statusInput("degraded")).toEqual({ status: ResourceStatus.DEGRADED, notDeployed: false });
		expect(statusInput("paused")).toEqual({ status: ResourceStatus.PAUSED, notDeployed: false });
		expect(statusInput(NOT_DEPLOYED)).toEqual({ status: ResourceStatus.UNSPECIFIED, notDeployed: true });
		expect(statusInput(ALL)).toEqual({ status: ResourceStatus.UNSPECIFIED, notDeployed: false });
		expect(statusInput(DRAFT)).toEqual({ status: ResourceStatus.UNSPECIFIED, notDeployed: false });
	});
});

describe("statusCounts", () => {
	test("reads each status and Not deployed from the facets, All from the total and Draft from the drafts", () => {
		const facets = create(ResourceFacetsSchema, {
			statuses: [
				{ status: ResourceStatus.HEALTHY, count: 3 },
				{ status: ResourceStatus.DEGRADED, count: 1 },
				{ status: ResourceStatus.PAUSED, count: 4 },
			],
			notDeployed: 2,
		});
		expect(Object.fromEntries(statusCounts(10, facets, 1))).toEqual({
			[ALL]: 10,
			[DRAFT]: 1,
			[NOT_DEPLOYED]: 2,
			healthy: 3,
			degraded: 1,
			paused: 4,
		});
	});

	test("has only the Draft count until the counts load", () => {
		expect(Object.fromEntries(statusCounts(undefined, undefined, 0))).toEqual({ [DRAFT]: 0 });
	});
});

describe("shownDrafts", () => {
	const drafts: { draft: Draft; regions: string[] }[] = [
		{ draft: draft("web"), regions: ["us-va-1"] },
		{ draft: draft("queue"), regions: ["us-ca-1"] },
	];
	const everything = { query: "", status: ALL, region: ALL, type: ALL };
	const names = (shown: typeof drafts) => shown.map((d) => d.draft.name);
	const regions = (d: (typeof drafts)[number]) => d.regions;

	test("match their name or image in a search under All and Draft", () => {
		expect(names(shownDrafts(drafts, everything))).toEqual(["web", "queue"]);
		expect(names(shownDrafts(drafts, { ...everything, query: "ACME/QUEUE" }))).toEqual(["queue"]);
		expect(names(shownDrafts(drafts, { ...everything, status: DRAFT, query: "web" }))).toEqual(["web"]);
	});

	test("are services with no status", () => {
		expect(shownDrafts(drafts, { ...everything, status: "healthy" })).toEqual([]);
		expect(shownDrafts(drafts, { ...everything, status: NOT_DEPLOYED })).toEqual([]);
		expect(shownDrafts(drafts, { ...everything, type: "database" })).toEqual([]);
		expect(names(shownDrafts(drafts, { ...everything, type: "service" }))).toEqual(["web", "queue"]);
	});

	test("are listed under their own type: a bucket draft under bucket, never under service", () => {
		const bucketDraft = {
			draft: { type: "bucket" as const, id: "d-media", name: "media", slug: "media", createdMs: 1, edits: {} },
			regions: [],
		};
		const mixed = [...drafts, bucketDraft];
		expect(names(shownDrafts(mixed, { ...everything, type: "bucket" }))).toEqual(["media"]);
		expect(names(shownDrafts(mixed, { ...everything, type: "service" }))).toEqual(["web", "queue"]);
		expect(names(shownDrafts(mixed, everything))).toEqual(["web", "queue", "media"]);
		expect(shownDrafts(mixed, { ...everything, type: "job" })).toEqual([]);
	});

	test("match a region filter and a region search by the regions given, none by default", () => {
		expect(shownDrafts(drafts, { ...everything, region: "us-ca-1" })).toEqual([]);
		expect(names(shownDrafts(drafts, { ...everything, region: "us-ca-1" }, regions))).toEqual(["queue"]);
		expect(names(shownDrafts(drafts, { ...everything, query: "US-VA" }, regions))).toEqual(["web"]);
	});
});

describe("resourcesOrder", () => {
	test("each column sorts in the active environment", () => {
		for (const [id, orderBy] of [
			["status", ResourceOrder.STATUS],
			["name", ResourceOrder.NAME],
			["created", ResourceOrder.CREATED],
		] as const) {
			expect(resourcesOrder({ id, desc: false }, "e-prod")).toEqual({
				orderBy,
				descending: false,
				sortEnvironmentId: "e-prod",
			});
		}
	});
});
