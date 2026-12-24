import { expect, test } from "bun:test";
import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { ListBucketObjectsResponseSchema } from "@gen/loco/resource/v1/resource_pb";

import {
	baseName,
	entryName,
	fileKind,
	folderCrumbs,
	folderPath,
	linkLifetime,
	listingEntries,
	neighbours,
	sizeWithBytes,
} from "./object-path";

test("a folder from the URL ends in a slash and never starts with one", () => {
	expect(folderPath(null)).toBe("");
	expect(folderPath("")).toBe("");
	expect(folderPath("photos")).toBe("photos/");
	expect(folderPath("/photos/2026/")).toBe("photos/2026/");
});

test("crumbs open each folder on the way down", () => {
	expect(folderCrumbs("")).toEqual([]);
	expect(folderCrumbs("photos/2026/")).toEqual([
		{ label: "photos", path: "photos/" },
		{ label: "2026", path: "photos/2026/" },
	]);
});

test("names drop the folder they are listed in", () => {
	expect(entryName("photos/cat.png", "photos/")).toBe("cat.png");
	expect(entryName("photos/2026/", "photos/")).toBe("2026/");
	expect(baseName("photos/cat.png")).toBe("cat.png");
});

const page = (folders: string[], keys: string[], next = "") =>
	create(ListBucketObjectsResponseSchema, {
		folders,
		objects: keys.map((key, i) => ({ key, sizeBytes: BigInt(i + 1), lastModified: timestampFromMs(1000 * (i + 1)) })),
		nextPageToken: next,
	});

test("loaded pages list each page's folders then its objects, in the order served", () => {
	const entries = listingEntries([page(["a/x/"], ["a/1"], "t"), page(["a/y/"], ["a/2"])], "a/");
	expect(entries.map((e) => `${e.kind}:${e.name}`)).toEqual(["folder:x/", "object:1", "folder:y/", "object:2"]);
	expect(entries[1]).toMatchObject({ sizeBytes: 1n, modifiedMs: 1000 });
});

test("the neighbours of an object are the objects around it, skipping folders", () => {
	const entries = listingEntries([page(["a/x/"], ["a/1", "a/2", "a/3"])], "a/");
	expect(neighbours(entries, "a/2")).toEqual({ previous: "a/1", next: "a/3" });
	expect(neighbours(entries, "a/1")).toEqual({ next: "a/2" });
	expect(neighbours(entries, "a/9")).toEqual({});
});

test("a size reads in units and in bytes", () => {
	expect(sizeWithBytes(1_234_567n)).toBe("1.2 MiB (1,234,567 bytes)");
	expect(sizeWithBytes(12n)).toBe("12 B (12 bytes)");
});

test("an object's icon follows its extension", () => {
	expect(fileKind("logo.PNG")).toBe("image");
	expect(fileKind("rows.csv")).toBe("sheet");
	expect(fileKind("backup.tar")).toBe("archive");
	expect(fileKind("README")).toBe("file");
});

test("a link says how long it works from the expiry the API gave", () => {
	const now = 1_000_000;
	expect(linkLifetime(now + 3_600_000, now)).toBe("1 hour");
	expect(linkLifetime(now + 7_200_000, now)).toBe("2 hours");
	expect(linkLifetime(now + 15 * 60_000, now)).toBe("15 minutes");
	expect(linkLifetime(now + 60_000, now)).toBe("1 minute");
	expect(linkLifetime(now + 86_400_000, now)).toBe("1 day");
	expect(linkLifetime(now + 7 * 86_400_000, now)).toBe("7 days");
	expect(linkLifetime(now + 7 * 86_400_000 - 90_000, now)).toBe("7 days");
	expect(linkLifetime(now + 3_600_000 + 90_000, now)).toBe("1 hour");
	expect(linkLifetime(undefined, now)).toBeNull();
});

test("a later page never moves the rows of an earlier one", () => {
	const first = page(["a/"], ["x"]);
	const second = page(["b/"], ["y"]);
	expect(listingEntries([first, second], "").map((entry) => entry.key)).toEqual(["a/", "x", "b/", "y"]);
	expect(listingEntries([first], "").map((entry) => entry.key)).toEqual(["a/", "x"]);
});
