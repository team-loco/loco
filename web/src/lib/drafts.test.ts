import { DatabaseEngine } from "@gen/loco/database/v1/database_pb";
import { describe, expect, test } from "bun:test";

import { create } from "@bufbuild/protobuf";
import { RegionAvailability, RegionInfoSchema } from "@gen/loco/resource/v1/resource_pb";

import {
	addDraft,
	storageRegion,
	editBucketDraft,
	draftSearchFields,
	setDraftDescription,
	draftIsPublic,
	draftListType,
	draftRegions,
	draftSource,
	draftSizing,
	draftsKey,
	editDraft,
	parseDrafts,
	removeDraft,
	type BucketDraft,
	type Draft,
	type ServiceDraft,
	jobSettings,
	setDraftImage,
	type JobDraft,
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
		expect(draftRegions(draft("a"), "us-va-1")).toEqual(["us-va-1"]);
		expect(draftRegions({ ...draft("a"), edits: { regions: ["us-ca-1"] } }, "us-va-1")).toEqual(["us-ca-1"]);
		expect(draftRegions({ ...draft("a"), edits: { regions: [] } }, "us-va-1")).toEqual([]);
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
	test("are stored and read back with their rules", () => {
		const drafts = [bucket("a", { region: "us-ca-1", rules: [{ prefix: "tmp/", days: "7" }] }), draft("b")];
		expect(parseDrafts(JSON.parse(JSON.stringify(drafts)))).toEqual(drafts);
	});

	test("a draft without a known type is dropped", () => {
		const { type: _type, ...untyped } = bucket("a");
		expect(parseDrafts([untyped, { ...bucket("b"), type: "queue" }])).toEqual([]);
	});

	test("a database draft is stored and read back, and lists with the services", () => {
		const database: Draft = {
			type: "database",
			id: "d",
			name: "d",
			slug: "d",
			createdMs: 1,
			edits: { engine: DatabaseEngine.REDIS },
		};
		expect(parseDrafts(JSON.parse(JSON.stringify([database])))).toEqual([database]);
		expect(draftListType(database)).toBe("service");
	});

	test("the region is the chosen one, else the default, where it is listed and online, else none", () => {
		const listed = [
			create(RegionInfoSchema, { region: "us-va-1", availability: RegionAvailability.AVAILABLE }),
			create(RegionInfoSchema, { region: "us-ca-1", availability: RegionAvailability.AVAILABLE }),
			create(RegionInfoSchema, { region: "eu-west-1", availability: RegionAvailability.OFFLINE }),
		];
		expect(storageRegion(bucket("a", { region: "us-ca-1" }), listed, "us-va-1")).toBe("us-ca-1");
		expect(storageRegion(bucket("a"), listed, "us-va-1")).toBe("us-va-1");
		expect(storageRegion(bucket("a"), listed, "")).toBe("");
		expect(storageRegion(bucket("a"), listed, "eu-west-1")).toBe("");
		expect(storageRegion(bucket("a", { region: "ap-south-1" }), listed, "us-va-1")).toBe("");
		expect(storageRegion(bucket("a", { region: "ap-south-1" }), undefined, "us-va-1")).toBe("ap-south-1");
	});

	test("edits reach only a bucket draft, and a description reaches either kind", () => {
		const drafts = [bucket("a"), draft("b")];
		const edited = editBucketDraft(editBucketDraft(drafts, "a", { region: "us-ca-1" }), "b", { region: "us-ca-1" });
		expect(edited[0]?.edits).toEqual({ region: "us-ca-1" });
		expect(edited[1]).toEqual(draft("b"));
		const described = setDraftDescription(setDraftDescription(drafts, "a", "files"), "b", "web");
		expect(described.map((d) => d.type !== "database" && d.edits.description)).toEqual(["files", "web"]);
	});

	test("have no sizing and list under the word bucket", () => {
		expect(draftSizing(bucket("a"), { cpu: "1", memory: "1Gi", minReplicas: 1, cpuTarget: 65 })).toBeUndefined();
		expect(draftSearchFields(bucket("a"))).toEqual(["bucket"]);
		expect(draftSource(bucket("a"))).toBe("");
	});
});

function job(id: string, edits: JobDraft["edits"] = {}): JobDraft {
	return { type: "job", id, image: "ghcr.io/acme/backup:1", name: id, slug: id, createdMs: 0, edits };
}

describe("job drafts", () => {
	const defaults = { cpu: "100m", memory: "128Mi", retries: 0, timeoutSeconds: 300 };

	test("deploy their edits over the installation's defaults", () => {
		expect(jobSettings(job("a"), defaults, "us-ca-1")).toEqual({
			schedule: "",
			timeZone: "UTC",
			regions: ["us-ca-1"],
			cpu: "100m",
			memory: "128Mi",
			command: [],
			args: [],
			retries: "0",
			timeoutSeconds: "300",
		});
		const edits = { schedule: "@daily", timeZone: "", regions: ["us-va-1"], cpu: "1", retries: "" };
		expect(jobSettings(job("a", edits), defaults, "us-ca-1")).toMatchObject(edits);
	});

	test("take a new image", () => {
		expect(setDraftImage([job("a")], "a", "nginx:1")[0]).toMatchObject({ image: "nginx:1" });
	});

	test("are listed and searched by their image", () => {
		expect(draftSource(job("a"))).toBe("ghcr.io/acme/backup");
		expect(draftSearchFields(job("a"))).toEqual(["ghcr.io/acme/backup:1", ""]);
	});
});
