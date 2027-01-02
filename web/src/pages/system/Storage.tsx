import { listClusterStorage, listStorageProblems } from "@gen/loco/admin/v1/storage-StorageAdminService_connectquery";
import {
	StorageKind,
	StorageProblemOrder,
	type ClusterStorage,
	type StorageProblem,
} from "@gen/loco/admin/v1/storage_pb";
import { keepPreviousData } from "@tanstack/react-query";
import { functionalUpdate } from "@tanstack/react-table";
import { BoxIcon, CircleCheckIcon, SearchXIcon, ServerIcon, TriangleAlertIcon } from "lucide-react";
import { parseAsBoolean, parseAsNumberLiteral, parseAsString, parseAsStringLiteral, useQueryStates } from "nuqs";
import { useEffect, useState } from "react";
import { useNavigate } from "react-router";

import { CellText, DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { EmptyState } from "@/components/design/EmptyState";
import { ErrorState } from "@/components/design/ErrorState";
import { FilterMenu } from "@/components/design/FilterMenu";
import { PickFilter } from "@/components/design/FilterPopover";
import { Page, PageHeader, Section } from "@/components/design/Page";
import { Pager } from "@/components/design/Pager";
import { SearchInput } from "@/components/design/SearchInput";
import { useShownPage, useTokenPage } from "@/hooks/useTokenPage";
import { formatBinary } from "@/lib/bucket";
import { formatCount } from "@/lib/format";
import { pageTokensParser, tokenPageLabel, tokenPager } from "@/lib/paging";
import { clusterPath, storageProblemsPath } from "@/lib/system";

import { SystemTime } from "./shared";
import {
	PROBLEMS,
	PROBLEM_TYPES,
	clusterWarnings,
	countIsStale,
	oldestCount,
	problemKey,
	problemStyle,
	problemType,
} from "./storage-model";
import { StorageProblemSheet } from "./StorageProblemSheet";
import { Backups, ObjectStoreSummary, ProblemLink, SilentSince, CountedAt, Warnings } from "./StorageValues";
import { STORAGE_POLL_MS, useClusterStorage } from "./useStorage";

const PAGE_SIZES = [25, 50, 100] as const;
const SORTS = ["since", "name", "organization"] as const;
const KINDS = ["volume", "bucket"] as const;
const ALL = "all";
const MAX_QUERY = 200;
const COUNT_CELL = "font-mono text-[12.5px]";
const NO_PROBLEMS: StorageProblem[] = [];

const PARAMS = {
	q: parseAsString.withDefault(""),
	cluster: parseAsString.withDefault(""),
	kind: parseAsStringLiteral(KINDS),
	problem: parseAsString.withDefault(""),
	sort: parseAsStringLiteral(SORTS).withDefault("since"),
	desc: parseAsBoolean.withDefault(true),
	pages: pageTokensParser,
	size: parseAsNumberLiteral(PAGE_SIZES).withDefault(PAGE_SIZES[0]),
	open: parseAsString.withDefault(""),
};

const KIND_OF = { volume: StorageKind.VOLUME, bucket: StorageKind.BUCKET } as const;
const ORDER_OF = {
	since: StorageProblemOrder.UNSPECIFIED,
	name: StorageProblemOrder.NAME,
	organization: StorageProblemOrder.ORGANIZATION,
} as const;
const KIND_OPTIONS = [
	{ value: ALL, label: "Volumes and buckets" },
	{ value: "volume", label: "Volumes" },
	{ value: "bucket", label: "Buckets" },
];
const PROBLEM_OPTIONS = [
	{ value: ALL, label: "All problems" },
	...PROBLEM_TYPES.map((type) => ({ value: PROBLEMS[type].alert, label: PROBLEMS[type].label })),
];

const NOT_COUNTED = <span className="text-fg3">—</span>;

const CLUSTER_COLUMNS = (metricsUnavailable: boolean, answeredAt: number): DataColumn<ClusterStorage>[] => [
	{
		id: "name",
		header: "Cluster",
		size: 130,
		minSize: 110,
		meta: { primary: true, fit: true, fitMax: 180 },
		cell: ({ row: { original: c } }) => (
			<span className="flex min-w-0 flex-col">
				<CellText text={c.clusterName} className="font-mono text-[13px]" />
				<Warnings words={clusterWarnings(c, metricsUnavailable)} />
				{countIsStale(c, answeredAt) && <CountedAt ts={c.countedAt} stacked />}
				{c.silentSince !== undefined && <SilentSince ts={c.silentSince} />}
			</span>
		),
	},
	{
		id: "volumes",
		header: "Volumes",
		size: 90,
		minSize: 80,
		meta: { hideOnMobile: true, align: "end", cellClassName: COUNT_CELL },
		cell: ({ row: { original: c } }) => {
			const off = <span className="text-fg3">Off</span>;
			if (c.countedAt === undefined) return c.volumesEnabled ? NOT_COUNTED : off;
			if (c.volumesEnabled) return formatCount(Number(c.volumeCount));
			if (c.volumeCount === 0n) return off;
			return (
				<span className="flex flex-col items-end">
					{formatCount(Number(c.volumeCount))}
					{off}
				</span>
			);
		},
	},
	{
		id: "volume-size",
		header: "Volume size",
		size: 105,
		minSize: 100,
		meta: { hideOnMobile: true, align: "end", cellClassName: COUNT_CELL },
		cell: ({ row: { original: c } }) =>
			c.countedAt !== undefined && (c.volumesEnabled || c.volumeCount > 0n)
				? formatBinary(Number(c.volumeBytes))
				: NOT_COUNTED,
	},
	{
		id: "backups",
		header: "Backups",
		size: 150,
		minSize: 130,
		cell: ({ row: { original: c } }) => <Backups cluster={c} />,
	},
	{
		id: "buckets",
		header: "Buckets",
		size: 80,
		minSize: 80,
		meta: { hideOnMobile: true, align: "end", cellClassName: COUNT_CELL },
		cell: ({ row: { original: c } }) => (c.countedAt === undefined ? NOT_COUNTED : formatCount(Number(c.bucketCount))),
	},
	{
		id: "store",
		header: "Object store",
		size: 160,
		minSize: 150,
		meta: { grow: true, hideOnMobile: true },
		cell: ({ row: { original: c } }) => <ObjectStoreSummary cluster={c} unavailable={metricsUnavailable} />,
	},
	{
		id: "problems",
		header: "Problems",
		size: 90,
		minSize: 90,
		meta: { align: "end", cellClassName: COUNT_CELL },
		cell: ({ row: { original: c } }) => {
			if (c.countedAt === undefined) return NOT_COUNTED;
			if (c.problemCount === 0n) return <span className="text-fg3">0</span>;
			return (
				<ProblemLink to={storageProblemsPath({ cluster: c.clusterId })}>
					{formatCount(Number(c.problemCount))}
				</ProblemLink>
			);
		},
	},
];

const PROBLEM_COLUMNS: DataColumn<StorageProblem>[] = [
	{
		id: "name",
		header: "Name",
		size: 130,
		minSize: 110,
		accessorFn: (p) => p.name,
		meta: { grow: true, primary: true },
		cell: ({ row: { original: p } }) => <CellText text={p.name} className="font-mono text-[13px]" />,
	},
	{
		id: "problem",
		header: "Problem",
		size: 150,
		minSize: 130,
		cell: ({ row: { original: p } }) => (
			<span className="text-warn-fg">{problemStyle(p.type)?.label ?? "Unknown problem"}</span>
		),
	},
	{
		id: "since",
		header: "Since",
		size: 165,
		minSize: 165,
		accessorFn: (p) => p.since?.seconds,
		cell: ({ row: { original: p } }) => <SystemTime ts={p.since} />,
	},
	{
		id: "organization",
		header: "Organization",
		size: 115,
		minSize: 100,
		accessorFn: (p) => p.orgName,
		meta: { hideOnMobile: true },
		cell: ({ row: { original: p } }) => <CellText text={p.orgName} />,
	},
	{
		id: "workspace",
		header: "Workspace",
		size: 100,
		minSize: 90,
		meta: { hideOnMobile: true },
		cell: ({ row: { original: p } }) => <CellText text={p.workspaceName} />,
	},
	{
		id: "environment",
		header: "Environment",
		size: 105,
		minSize: 100,
		meta: { hideOnMobile: true },
		cell: ({ row: { original: p } }) => <CellText text={p.environmentName} />,
	},
	{
		id: "cluster",
		header: "Cluster",
		size: 100,
		minSize: 90,
		meta: { hideOnMobile: true },
		cell: ({ row: { original: p } }) => (
			<span className="flex min-w-0 flex-col">
				<CellText text={p.clusterName} className="font-mono text-[12.5px]" />
				{p.clusterSilentSince !== undefined && <span className="text-[12px] text-warn-fg">Not reporting</span>}
			</span>
		),
	},
];

/** The clusters to pick from, with a filtered ID that is not among them under its own name. */
function clusterOptions(clusters: ClusterStorage[], picked: string) {
	const options = clusters.map((c) => ({ id: c.clusterId, name: c.clusterName }));
	const unknown = picked !== "" && !options.some((o) => o.id === picked);
	return unknown ? [...options, { id: picked, name: picked }] : options;
}

export function SystemStorage() {
	const navigate = useNavigate();
	const storage = useClusterStorage();
	const [params, setParams] = useQueryStates(PARAMS, { history: "replace" });
	const { q, cluster, kind, problem, sort, desc, size } = params;
	const needle = q.trim();
	const type = problemType(problem);
	const input = {
		query: needle,
		clusterId: cluster,
		kind: kind === null ? StorageKind.UNSPECIFIED : KIND_OF[kind],
		types: type === undefined ? [] : [type],
		orderBy: ORDER_OF[sort],
		descending: desc,
	};
	const page = useTokenPage(
		listStorageProblems,
		{ ...input, pageSize: size },
		params.pages,
		{ placeholderData: keepPreviousData, refetchInterval: STORAGE_POLL_MS },
		input,
	);
	const rows = page.query.data?.problems ?? NO_PROBLEMS;
	const pager = tokenPager(params.pages, page.nextPageToken, (pages) => {
		if (!page.query.isPlaceholderData) void setParams({ pages });
	});
	const shown = useShownPage(
		pager.page,
		tokenPageLabel(pager.page, size, rows.length, page.total),
		page.query.isPlaceholderData,
	);
	const warned = (c: ClusterStorage) => Number(clusterWarnings(c, storage.metricsUnavailable).length > 0);
	const clusterTable = useDataTable("system-storage-clusters", {
		columns: CLUSTER_COLUMNS(storage.metricsUnavailable, storage.answeredAt),
		data: storage.clusters.toSorted((a, b) => warned(b) - warned(a)),
		getRowId: (c) => c.clusterId,
	});
	const emptied = pager.page > 0 && !page.query.isPlaceholderData && page.query.data?.problems.length === 0;
	useEffect(() => {
		if (emptied) void setParams({ pages: null });
	}, [emptied, setParams]);
	const sorting = [{ id: sort, desc }];
	const table = useDataTable("system-storage-problems", {
		columns: PROBLEM_COLUMNS,
		data: rows,
		getRowId: problemKey,
		state: { sorting },
		manualSorting: true,
		onSortingChange: (updater) => {
			const next = functionalUpdate(updater, sorting)[0];
			const column = SORTS.find((s) => s === next?.id);
			if (next !== undefined && column !== undefined) void setParams({ sort: column, desc: next.desc, pages: null });
		},
	});
	const filtered = needle !== "" || cluster !== "" || kind !== null || type !== undefined;
	const empty = filtered ? (
		<EmptyState icon={<SearchXIcon />} title="No matches" query={needle} />
	) : (
		<EmptyState icon={<CircleCheckIcon />} title="No volume or bucket problems" />
	);
	const listed = rows.find((p) => problemKey(p) === params.open);
	const [kept, setKept] = useState(listed);
	if (listed !== undefined && listed !== kept) setKept(listed);
	const opened = listed ?? (kept !== undefined && problemKey(kept) === params.open ? kept : undefined);

	return (
		<Page>
			<PageHeader title="Storage" />
			<Section title="Clusters" meta={<CountedAt ts={oldestCount(storage.clusters)} />}>
				{storage.error !== null ? (
					<ErrorState
						error={storage.error}
						what="the cluster storage"
						rpc={listClusterStorage}
						onRetry={storage.refetch}
					/>
				) : (
					<DataTable
						table={clusterTable}
						label="Storage by cluster"
						loading={storage.isLoading}
						empty={<EmptyState icon={<ServerIcon />} title="No clusters" />}
						rowAction="navigate"
						rowLabel={(row) => `Open ${row.original.clusterName}`}
						onRowClick={(row) => {
							void navigate(clusterPath(row.original.clusterId));
						}}
					/>
				)}
			</Section>
			<Section
				title="Problems"
				filters={
					<>
						<PickFilter
							icon={<ServerIcon />}
							label="Cluster"
							items={clusterOptions(storage.clusters, cluster)}
							placeholder="Find a cluster"
							value={cluster}
							onChange={(id) => {
								void setParams({ cluster: id === "" ? null : id, pages: null });
							}}
						/>
						<FilterMenu
							label="Kind"
							icon={<BoxIcon />}
							value={kind ?? ALL}
							options={KIND_OPTIONS}
							onChange={(value) => {
								void setParams({ kind: KINDS.find((k) => k === value) ?? null, pages: null });
							}}
						/>
						<FilterMenu
							label="Problem"
							icon={<TriangleAlertIcon />}
							value={type === undefined ? ALL : problem}
							options={PROBLEM_OPTIONS}
							onChange={(value) => {
								void setParams({ problem: value === ALL ? null : value, pages: null });
							}}
						/>
					</>
				}
				search={
					<SearchInput
						value={q}
						maxLength={MAX_QUERY}
						onChange={(e) => {
							void setParams({ q: e.target.value === "" ? null : e.target.value, pages: null });
						}}
						onClear={() => {
							void setParams({ q: null, pages: null });
						}}
						placeholder="Search by name, organization or workspace"
						aria-label="Search storage problems"
					/>
				}
			>
				{page.error !== null ? (
					<ErrorState
						error={page.error}
						what="the storage problems"
						rpc={listStorageProblems}
						onRetry={page.query.refetch}
					/>
				) : (
					<>
						<DataTable
							table={table}
							label="Storage problems"
							loading={page.query.isPending}
							empty={empty}
							rowLabel={(row) => `Open ${row.original.name}`}
							onRowClick={(row) => {
								void setParams({ open: problemKey(row.original) });
							}}
						/>
						<Pager
							label={shown.label}
							page={shown.page}
							total={rows.length}
							pageSizes={PAGE_SIZES}
							pageSize={size}
							onPageSize={(next) => {
								void setParams({ size: PAGE_SIZES.find((n) => n === next) ?? null, pages: null });
							}}
							loading={page.query.isPlaceholderData}
							onFirst={pager.onFirst}
							onPrev={pager.onPrev}
							onNext={pager.onNext}
						/>
					</>
				)}
			</Section>
			<StorageProblemSheet
				problem={opened}
				listed={listed !== undefined}
				onClose={() => {
					void setParams({ open: null });
				}}
			/>
		</Page>
	);
}
