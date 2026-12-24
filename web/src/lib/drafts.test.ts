import { create } from "@bufbuild/protobuf";
import { RegionAvailability, RegionInfoSchema } from "@gen/loco/resource/v1/resource_pb";
import { describe, expect, test } from "bun:test";

import {
	addDraft,
	bucketRegion,
	editBucketDraft,
	draftSearchFields,
	setDraftDescription,
	draftIsPublic,
	draftPort,
	draftRegions,
	draftSource,
	draftSizing,
	draftsKey,
	editDraft,
	parseDrafts,
	removeDraft,
	type BucketDraft,
	type ServiceDraft,
} from "./drafts";

function draft(id: string, name = id): ServiceDraft {
	return { type: "service", id, name, slug: name, image: `ghcr.io/acme/${name}:1`, createdMs: 1, edits: {} };
}

describe("draftsKey", () => {
	test("keeps organizations, workspaces and environments apart", () => {
		const keys = new Set([
			draftsKey("o1", "w1", "e1"),
			draftsKey("o2", "w1", "e1"),
			draftsKey("o1", "w2", "e1"),
			draftsKey("o1", "w1", "e2"),
		]);
		expect(keys.size).toBe(4);
	});
});

describe("parseDrafts", () => {
	test("reads back what was stored", () => {
		const drafts = [draft("a"), { ...draft("b"), edits: { replicas: 3, regions: ["us-va-1"] } }];
		expect(parseDrafts(JSON.parse(JSON.stringify(drafts)))).toEqual(drafts);
	});

	test("returns no drafts for a missing or foreign value", () => {
		expect(parseDrafts(null)).toEqual([]);
		expect(parseDrafts({ id: "a" })).toEqual([]);
	});

	test("drops a draft whose command or arguments are not lists of entries", () => {
		const stored = [
			{ ...draft("a"), edits: { command: ["/serve"], args: ["-c", ""] } },
			{ ...draft("b"), edits: { command: "/serve" } },
			{ ...draft("c"), edits: { args: "-c" } },
		];
		expect(parseDrafts(stored).map((d) => d.id)).toEqual(["a"]);
	});

	test("drops entries that are not drafts", () => {
		expect(parseDrafts([draft("a"), { id: "b" }, null, 3])).toEqual([draft("a")]);
	});
});

describe("draft changes", () => {
	test("add appends, edit merges into one draft, remove drops one", () => {
		const added = addDraft([draft("a")], draft("b"));
		expect(added.map((d) => d.id)).toEqual(["a", "b"]);
		const edited = editDraft(editDraft(added, "b", { cpu: "1" }), "b", { memory: "2Gi" });
		expect(edited[0]).toEqual(draft("a"));
		expect(edited[1]?.edits).toEqual({ cpu: "1", memory: "2Gi" });
		expect(removeDraft(edited, "a").map((d) => d.id)).toEqual(["b"]);
	});
});

describe("draft placement", () => {
	test("regions default to the installation's default region until edited", () => {
		expect(draftRegions(draft("a"), "us-va-1", [])).toEqual(["us-va-1"]);
		expect(draftRegions({ ...draft("a"), edits: { regions: ["us-ca-1"] } }, "us-va-1", [])).toEqual(["us-ca-1"]);
		expect(draftRegions({ ...draft("a"), edits: { regions: [] } }, "us-va-1", [])).toEqual([]);
	});

	test("a service starts in the only available region when the environment lacks the default", () => {
		const west = create(RegionInfoSchema, { region: "us-ca-1", availability: RegionAvailability.AVAILABLE });
		const east = create(RegionInfoSchema, { region: "us-va-1", availability: RegionAvailability.AVAILABLE });
		const offline = create(RegionInfoSchema, { region: "eu-north-1", availability: RegionAvailability.OFFLINE });
		const full = create(RegionInfoSchema, { region: "us-va-1", availability: RegionAvailability.FULL });
		expect(draftRegions(draft("a"), "", [west])).toEqual(["us-ca-1"]);
		expect(draftRegions(draft("a"), "", [west, offline, full])).toEqual(["us-ca-1"]);
		expect(draftRegions(draft("a"), "ap-south-1", [west])).toEqual(["us-ca-1"]);
		expect(draftRegions(draft("a"), "", [west, east])).toEqual([]);
		expect(draftRegions(draft("a"), "", [offline])).toEqual([]);
		expect(draftRegions(draft("a"), "us-va-1", [west, full])).toEqual(["us-va-1"]);
		expect(draftRegions({ ...draft("a"), edits: { regions: ["us-va-1"] } }, "", [west])).toEqual(["us-va-1"]);
		expect(draftRegions(bucket("a"), "", [west])).toEqual([]);
	});

	test("sizing comes from the draft's edits, then the service defaults", () => {
		const defaults = { cpu: "500m", memory: "1Gi", minReplicas: 1, cpuTarget: 65 };
		expect(draftSizing(draft("a"), defaults)).toEqual({
			cpu: "500m",
			memory: "1Gi",
			replicas: 1,
			maxReplicas: 1,
			cpuTarget: 65,
		});
		expect(draftSizing({ ...draft("a"), edits: { cpu: "2", replicas: 3 } }, defaults)).toEqual({
			cpu: "2",
			memory: "1Gi",
			replicas: 3,
			maxReplicas: 3,
			cpuTarget: 65,
		});
	});

	test("a port is undecided until edited or created with, and an emptied one stays empty", () => {
		const created = { resourceId: "res-1", sourceSaved: false, buildId: undefined };
		expect(draftPort(draft("a"))).toBeUndefined();
		expect(draftPort({ ...draft("a"), edits: { port: "8080" } })).toBe("8080");
		expect(draftPort({ ...draft("a"), edits: { port: "" } })).toBe("");
		expect(draftPort({ ...draft("a"), progress: { ...created, port: "3000" } })).toBe("3000");
		expect(draftPort({ ...draft("a"), progress: created })).toBe("");
	});

	test("a draft is public until switched to internal", () => {
		expect(draftIsPublic(draft("a"))).toBe(true);
		expect(draftIsPublic({ ...draft("a"), edits: { isPublic: false } })).toBe(false);
	});
});

describe("draftSource", () => {
	test("names the repository of a draft that builds from one, else its image", () => {
		const source = { installationId: "7", repository: "acme/web", branch: "main", folder: ".", dockerfilePath: "" };
		expect(draftSource({ ...draft("a"), image: "", edits: { source } })).toBe("acme/web");
		expect(draftSource(draft("b", "shop"))).toBe("ghcr.io/acme/shop");
	});
});

function bucket(id: string, edits: BucketDraft["edits"] = {}): BucketDraft {
	return { type: "bucket", id, name: id, slug: id, createdMs: 1, edits };
}

describe("bucket drafts", () => {
	test("are stored and read back with their rules", () => {
		const drafts = [bucket("a", { region: "us-ca-1", rules: [{ prefix: "tmp/", days: "7" }] }), draft("b")];
		expect(parseDrafts(JSON.parse(JSON.stringify(drafts)))).toEqual(drafts);
	});

	test("a draft without a known type is dropped", () => {
		const { type: _type, ...untyped } = bucket("a");
		expect(parseDrafts([untyped, { ...bucket("b"), type: "database" }])).toEqual([]);
	});

	test("the region is the chosen one, else the default, else none", () => {
		expect(bucketRegion(bucket("a", { region: "us-ca-1" }), "us-va-1")).toBe("us-ca-1");
		expect(bucketRegion(bucket("a"), "us-va-1")).toBe("us-va-1");
		expect(bucketRegion(bucket("a"), "")).toBe("");
		expect(draftRegions(bucket("a"), "us-va-1", [])).toEqual(["us-va-1"]);
		expect(draftRegions(bucket("a"), "", [])).toEqual([]);
	});

	test("edits reach only a bucket draft, and a description reaches either kind", () => {
		const drafts = [bucket("a"), draft("b")];
		const edited = editBucketDraft(editBucketDraft(drafts, "a", { region: "us-ca-1" }), "b", { region: "us-ca-1" });
		expect(edited[0]?.edits).toEqual({ region: "us-ca-1" });
		expect(edited[1]).toEqual(draft("b"));
		const described = setDraftDescription(setDraftDescription(drafts, "a", "files"), "b", "web");
		expect(described.map((d) => d.edits.description)).toEqual(["files", "web"]);
	});

	test("have no sizing and list under the word bucket", () => {
		expect(draftSizing(bucket("a"), { cpu: "1", memory: "1Gi", minReplicas: 1, cpuTarget: 65 })).toBeUndefined();
		expect(draftSearchFields(bucket("a"))).toEqual(["bucket"]);
		expect(draftSource(bucket("a"))).toBe("");
	});
});
