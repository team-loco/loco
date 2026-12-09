import { FileArchiveIcon, FileIcon, FileImageIcon, FileSpreadsheetIcon, FolderIcon } from "lucide-react";

import { cn } from "@/lib/utils";

import { type ObjectEntry, fileKind } from "./object-path";

const FILE_ICONS = {
	image: FileImageIcon,
	sheet: FileSpreadsheetIcon,
	archive: FileArchiveIcon,
	file: FileIcon,
};

/** A folder or the kind of file an entry is. */
export function ObjectIcon({ entry, className }: { entry: Pick<ObjectEntry, "kind" | "name">; className?: string }) {
	const Icon = entry.kind === "folder" ? FolderIcon : FILE_ICONS[fileKind(entry.name)];
	return <Icon aria-hidden className={cn("size-4 shrink-0 text-fg3", className)} />;
}
