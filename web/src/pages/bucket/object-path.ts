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

/** The lifetimes a person picks for a link; the API allows a minute to 7 days. */
export const LINK_LIFETIMES = [
	{ value: "3600", label: "1 hour" },
	{ value: "86400", label: "1 day" },
	{ value: "604800", label: "7 days" },
] as const;

export const DEFAULT_LINK_SECONDS = "3600";

/** How long a link made at `nowMs` works until `expiresMs`, such as "15 minutes", "1 hour" or "7 days"; null when the API gave no expiry. */
export function linkLifetime(expiresMs: number | undefined, nowMs: number): string | null {
	if (expiresMs === undefined) return null;
	const minutes = Math.max(1, Math.round((expiresMs - nowMs) / 60_000));
	// The browser's clock can differ from the API's by minutes, so a longer lifetime rounds to its larger unit.
	if (minutes < 55) return pluralize(minutes, "minute");
	const hours = Math.round(minutes / 60);
	return hours < 24 ? pluralize(hours, "hour") : pluralize(Math.round(hours / 24), "day");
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
