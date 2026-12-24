import type { ConnectError } from "@connectrpc/connect";
import { useInfiniteQuery } from "@connectrpc/connect-query";
import { keepPreviousData } from "@tanstack/react-query";
import { listBucketObjects } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";
import { FolderOpenIcon } from "lucide-react";
import { useDeferredValue, useState } from "react";

import { Breadcrumb, BreadcrumbItem, BreadcrumbList, BreadcrumbSeparator } from "@/components/design/Breadcrumb";
import { Button } from "@/components/design/Button";
import { type DataColumn, CellText, DataTable, useDataTable } from "@/components/design/DataTable";
import { EmptyState } from "@/components/design/EmptyState";
import { ErrorState, PartialError } from "@/components/design/ErrorState";
import { SearchInput } from "@/components/design/SearchInput";
import { Spinner } from "@/components/design/Spinner";
import { TimeAgo } from "@/components/design/TableCells";
import { useNow } from "@/hooks/useNow";
import { formatBinary } from "@/lib/bucket";

import { ObjectDrawer } from "./ObjectDrawer";
import { ObjectIcon } from "./ObjectIcon";
import { OBJECT_PAGE_SIZE, type ObjectEntry, folderCrumbs, listingEntries, neighbours } from "./object-path";

const CLOCK_TICK_MS = 30_000;

function columns(nowMs: number): DataColumn<ObjectEntry>[] {
	return [
		{
			id: "name",
			header: "Name",
			size: 320,
			meta: { primary: true, grow: true },
			cell: ({ row }) => (
				<span className="flex min-w-0 items-center gap-2">
					<ObjectIcon entry={row.original} />
					<CellText text={row.original.name} className="font-mono text-[12.5px]" />
				</span>
			),
		},
		{
			id: "size",
			header: "Size",
			size: 110,
			meta: { fit: true, align: "end" },
			cell: ({ row }) => (
				<span className="font-mono text-[12px] text-fg2">
					{row.original.kind === "object" ? formatBinary(Number(row.original.sizeBytes)) : "—"}
				</span>
			),
		},
		{
			id: "modified",
			header: "Last modified",
			size: 150,
			meta: { fit: true },
			cell: ({ row }) =>
				row.original.kind === "object" ? (
					<span className="text-[12.5px] text-fg2">
						<TimeAgo ms={row.original.modifiedMs} nowMs={nowMs} />
					</span>
				) : (
					<span className="text-fg3">—</span>
				),
		},
	];
}

/** One folder of a bucket, listed a page at a time from the server, with its crumbs, a filter on the names and the drawer of an open object. */
export function ObjectBrowser({
	resource,
	environmentId,
	canDeleteObjects,
	path,
	objectKey,
	onPath,
	onObject,
}: {
	resource: Resource;
	environmentId: string;
	/** Whether the caller can delete objects, which needs write access; listing and links need read. */
	canDeleteObjects: boolean;
	path: string;
	objectKey: string | null;
	onPath: (path: string) => void;
	onObject: (key: string | null) => void;
}) {
	const nowMs = useNow(CLOCK_TICK_MS).getTime();
	const [filter, setFilter] = useState("");
	const [retry, setRetry] = useState<{ key: string; error: ConnectError } | null>(null);
	const prefix = path + useDeferredValue(filter).replace(/^\/+/, "");
	const query = useInfiniteQuery(
		listBucketObjects,
		{ resourceId: resource.id, environmentId, prefix, pageSize: OBJECT_PAGE_SIZE, pageToken: "" },
		{
			placeholderData: keepPreviousData,
			pageParamKey: "pageToken",
			getNextPageParam: (last) => last.nextPageToken || undefined,
		},
	);
	const entries = listingEntries(query.data?.pages ?? [], path);
	const table = useDataTable("bucket-objects", { columns: columns(nowMs), data: entries, getRowId: (e) => e.key });
	const open = entries.find((entry) => entry.kind === "object" && entry.key === objectKey);
	const around = objectKey === null ? {} : neighbours(entries, objectKey);
	const crumbs = [{ label: resource.name, path: "" }, ...folderCrumbs(path)];
	const filtered = filter !== "";
	const bucketTop = path === "" && !filtered;
	const listingKey = JSON.stringify([resource.id, environmentId, prefix]);
	const error = query.error ?? (retry?.key === listingKey ? retry.error : null);

	let body;
	if (error !== null && query.data === undefined) {
		body = (
			<ErrorState
				error={error}
				what="objects"
				rpc={listBucketObjects}
				onRetry={async () => {
					// A refetch with no data clears the query's error until it settles.
					const attempt = { key: listingKey, error };
					setRetry(attempt);
					try {
						await query.refetch();
					} finally {
						setRetry((current) => (current === attempt ? null : current));
					}
				}}
			/>
		);
	} else if (query.isLoading) {
		body = (
			<div role="status" className="flex items-center gap-2.5 px-5 py-6 text-[13px] text-fg3">
				<Spinner />
				{`Listing ${resource.name}/${path}`}
			</div>
		);
	} else if (entries.length === 0 && bucketTop) {
		body = (
			<EmptyState icon={<FolderOpenIcon />} title="No objects yet">
				Use an S3 client with the bucket's connection details to upload objects.
			</EmptyState>
		);
	} else if (entries.length === 0) {
		body = <EmptyState title={filtered ? `Nothing in this folder starts with “${filter}”.` : "This folder is empty"} />;
	} else {
		body = (
			<>
				{query.error !== null && (
					<div className="px-5 pb-2.5">
						<PartialError
							title="Couldn't load more"
							detail="Showing what loaded so far."
							error={query.error}
							onRetry={query.fetchNextPage}
						/>
					</div>
				)}
				<DataTable
					table={table}
					label="Objects"
					activeRowId={objectKey}
					rowLabel={(row) =>
						row.original.kind === "folder" ? `Open folder ${row.original.name}` : `Details for ${row.original.name}`
					}
					onRowClick={(row) => {
						if (row.original.kind === "folder") onPath(row.original.key);
						else onObject(row.original.key);
					}}
				/>
				{query.hasNextPage && (
					<div className="flex justify-center border-t border-line2 py-3">
						<Button
							variant="ghost"
							size="sm"
							disabled={query.isFetchingNextPage}
							onClick={() => {
								void query.fetchNextPage();
							}}
						>
							{`Load the next ${String(OBJECT_PAGE_SIZE)}`}
						</Button>
					</div>
				)}
			</>
		);
	}
	return (
		<>
			<div className="flex flex-wrap items-center gap-x-4 gap-y-2 px-5 py-3">
				<Breadcrumb aria-label="Folder" className="min-w-0 flex-1">
					<BreadcrumbList className="flex-wrap">
						{crumbs.map((crumb, i) => (
							<BreadcrumbItem key={crumb.path}>
								<button
									type="button"
									aria-current={i === crumbs.length - 1 ? "page" : undefined}
									className="rounded-sm px-1 font-mono text-[12.5px] text-fg2 hover:text-foreground aria-[current=page]:text-foreground"
									onClick={() => {
										onPath(crumb.path);
									}}
								>
									{crumb.label}
								</button>
								<BreadcrumbSeparator aria-hidden>/</BreadcrumbSeparator>
							</BreadcrumbItem>
						))}
					</BreadcrumbList>
				</Breadcrumb>
				<div className="w-full max-w-[280px] max-sm:max-w-none">
					<SearchInput
						aria-label="Filter this folder"
						placeholder="Filter this folder"
						spellCheck={false}
						autoComplete="off"
						value={filter}
						onChange={(event) => {
							setFilter(event.target.value);
						}}
						onClear={() => {
							setFilter("");
						}}
					/>
				</div>
			</div>
			{body}
			<ObjectDrawer
				resourceId={resource.id}
				environmentId={environmentId}
				canDeleteObjects={canDeleteObjects}
				objectKey={objectKey}
				entry={open?.kind === "object" ? open : undefined}
				previous={around.previous}
				next={around.next}
				nowMs={nowMs}
				onOpen={onObject}
				onClose={() => {
					onObject(null);
				}}
			/>
		</>
	);
}
