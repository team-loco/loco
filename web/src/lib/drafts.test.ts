import { describe, expect, test } from "bun:test";
import { create } from "@bufbuild/protobuf";
import { RegionAvailability, RegionInfoSchema } from "@gen/loco/resource/v1/resource_pb";

import {
	addDraft,
	bucketRegion,
	editBucketDraft,
	draftSearchFields,
	setDraftDescription,
	draftIsPublic,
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
	const regions = [create(RegionInfoSchema, { region: "us-va-1" }), create(RegionInfoSchema, { region: "us-ca-1" })];

	test("regions default to the installation's default region until edited", () => {
		expect(draftRegions(draft("a"), regions, "us-va-1")).toEqual(["us-va-1"]);
		expect(draftRegions({ ...draft("a"), edits: { regions: ["us-ca-1"] } }, regions, "us-va-1")).toEqual(["us-ca-1"]);
		expect(draftRegions({ ...draft("a"), edits: { regions: [] } }, regions, "us-va-1")).toEqual([]);
	});

	test("a lone available region is selected when the default region is unset or not listed", () => {
		const up = (region: string, availability: RegionAvailability) => create(RegionInfoSchema, { region, availability });
		const lone = [up("us-va-1", RegionAvailability.AVAILABLE)];
		const offline = up("us-ca-1", RegionAvailability.OFFLINE);
		expect(draftRegions(draft("a"), lone, "")).toEqual(["us-va-1"]);
		expect(draftRegions(draft("a"), lone, "in-mh-1")).toEqual(["us-va-1"]);
		expect(draftRegions(draft("a"), [...lone, offline], "")).toEqual(["us-va-1"]);
		expect(draftRegions(draft("a"), [...lone, offline], "us-ca-1")).toEqual(["us-ca-1"]);
		expect(draftRegions(draft("a"), [offline], "")).toEqual([]);
		expect(draftRegions(draft("a"), [...lone, up("us-ca-1", RegionAvailability.AVAILABLE)], "")).toEqual([]);
	});

	test("a full default region is not selected", () => {
		const full = create(RegionInfoSchema, { region: "us-ca-1", availability: RegionAvailability.FULL });
		const lone = create(RegionInfoSchema, { region: "us-va-1", availability: RegionAvailability.AVAILABLE });
		expect(draftRegions(draft("a"), [full, lone], "us-ca-1")).toEqual(["us-va-1"]);
		expect(draftRegions(draft("a"), [full], "us-ca-1")).toEqual([]);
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
	const regions = [create(RegionInfoSchema, { region: "us-va-1" }), create(RegionInfoSchema, { region: "us-ca-1" })];

	test("are stored and read back with their rules", () => {
		const drafts = [bucket("a", { region: "us-ca-1", rules: [{ prefix: "tmp/", days: "7" }] }), draft("b")];
		expect(parseDrafts(JSON.parse(JSON.stringify(drafts)))).toEqual(drafts);
	});

	test("a draft without a known type is dropped", () => {
		const { type: _type, ...untyped } = bucket("a");
		expect(parseDrafts([untyped, { ...bucket("b"), type: "database" }])).toEqual([]);
	});

	test("the region is the chosen one, else the default, else none", () => {
		expect(bucketRegion(bucket("a", { region: "us-ca-1" }), regions, "us-va-1")).toBe("us-ca-1");
		expect(bucketRegion(bucket("a"), regions, "us-va-1")).toBe("us-va-1");
		expect(bucketRegion(bucket("a"), regions, "")).toBe("");
		expect(draftRegions(bucket("a"), regions, "us-va-1")).toEqual(["us-va-1"]);
		expect(draftRegions(bucket("a"), regions, "")).toEqual([]);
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
