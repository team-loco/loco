import type { BucketObject, ListBucketObjectsResponse } from "@gen/loco/resource/v1/resource_pb";

import { formatBinary } from "@/lib/bucket";
import { formatCount, pluralize } from "@/lib/format";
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

/** The loaded pages of a folder as rows, each page's subfolders then its objects, in the order served, so loading more rows never moves the rows already shown. */
export function listingEntries(pages: readonly ListBucketObjectsResponse[], folder: string): ObjectEntry[] {
	return pages.flatMap((page) => [
		...page.folders.map((key): ObjectEntry => ({ kind: "folder", key, name: entryName(key, folder) })),
		...page.objects.map((object) => objectEntry(object, folder)),
	]);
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

/** A size as "12.4 GiB (13,300,000,000 bytes)". */
export function sizeWithBytes(bytes: bigint): string {
	return `${formatBinary(Number(bytes))} (${formatCount(Number(bytes))} bytes)`;
}

/** Seconds as the largest unit that divides them, such as "15 minutes" or "7 days". */
function lifetimeLabel(seconds: number): string {
	if (seconds % 86_400 === 0) return pluralize(seconds / 86_400, "day");
	if (seconds % 3600 === 0) return pluralize(seconds / 3600, "hour");
	return seconds % 60 === 0 ? pluralize(seconds / 60, "minute") : pluralize(seconds, "second");
}

/** The lifetimes offered for a link, shortest first: 1 hour, 1 day, 7 days and the API's default. */
export function linkLifetimes(defaultSeconds: number | undefined): { value: string; label: string }[] {
	const offered = new Set([3600, 86_400, 604_800]);
	if (defaultSeconds !== undefined) offered.add(defaultSeconds);
	return [...offered]
		.toSorted((a, b) => a - b)
		.map((seconds) => ({ value: String(seconds), label: lifetimeLabel(seconds) }));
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
