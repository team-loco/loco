import type { BucketObject, ListBucketObjectsResponse } from "@gen/loco/resource/v1/resource_pb";

import { formatBytes } from "@/lib/traffic";
import { formatCount } from "@/lib/format";
import { maybeTsMs } from "@/lib/time";

export const OBJECT_PAGE_SIZE = 50;

export interface Crumb {
	label: string;
	path: string;
}

/** One row of a folder listing: a subfolder, or an object with the facts the list carries. */
export type ObjectEntry =
	| { kind: "folder"; key: string; name: string }
	| { kind: "object"; key: string; name: string; sizeBytes: bigint; modifiedMs: number | undefined };

/** A folder from the URL: no leading slash and a trailing one, empty for the top of the bucket. */
export function folderPath(raw: string | null): string {
	const trimmed = (raw ?? "").replace(/^\/+/, "");
	return trimmed === "" || trimmed.endsWith("/") ? trimmed : `${trimmed}/`;
}

/** One crumb per folder of `path`, each holding the folder it opens. */
export function folderCrumbs(path: string): Crumb[] {
	const parts = path.split("/").filter((part) => part !== "");
	return parts.map((label, i) => ({ label, path: `${parts.slice(0, i + 1).join("/")}/` }));
}

/** A key as listed in `folder`: without the folder it sits in. */
export function entryName(key: string, folder: string): string {
	return key.startsWith(folder) ? key.slice(folder.length) : key;
}

function objectEntry(object: BucketObject, folder: string): ObjectEntry {
	return {
		kind: "object",
		key: object.key,
		name: entryName(object.key, folder),
		sizeBytes: object.sizeBytes,
		modifiedMs: maybeTsMs(object.lastModified),
	};
}

/** The loaded pages of a folder as rows: every subfolder first, then every object, each in the order served. */
export function listingEntries(pages: readonly ListBucketObjectsResponse[], folder: string): ObjectEntry[] {
	const folders = pages.flatMap((page) =>
		page.folders.map((key): ObjectEntry => ({ kind: "folder", key, name: entryName(key, folder) })),
	);
	return [...folders, ...pages.flatMap((page) => page.objects.map((object) => objectEntry(object, folder)))];
}

/** The key before and after `key` among the listed objects. */
export function neighbours(entries: readonly ObjectEntry[], key: string): { previous?: string; next?: string } {
	const keys = entries.filter((entry) => entry.kind === "object").map((entry) => entry.key);
	const at = keys.indexOf(key);
	if (at === -1) return {};
	const previous = keys[at - 1];
	const next = keys[at + 1];
	return { ...(previous === undefined ? {} : { previous }), ...(next === undefined ? {} : { next }) };
}

/** A size as "13.3 GB (13,300,000,000 bytes)". */
export function sizeWithBytes(bytes: bigint): string {
	return `${formatBytes(Number(bytes))} (${formatCount(Number(bytes))} bytes)`;
}

/** The name of the last path segment of a key. */
export function baseName(key: string): string {
	return key.slice(key.lastIndexOf("/") + 1);
}

export type FileKind = "image" | "sheet" | "archive" | "file";

const IMAGE_EXTENSIONS = new Set(["webp", "jpg", "jpeg", "png", "gif", "svg", "ico", "avif"]);
const ARCHIVE_EXTENSIONS = new Set(["zip", "gz", "tar", "tgz", "7z"]);

/** What an object's name says it is, for its icon. */
export function fileKind(name: string): FileKind {
	const extension = name.includes(".") ? name.slice(name.lastIndexOf(".") + 1).toLowerCase() : "";
	if (IMAGE_EXTENSIONS.has(extension)) return "image";
	if (extension === "csv") return "sheet";
	return ARCHIVE_EXTENSIONS.has(extension) ? "archive" : "file";
}
