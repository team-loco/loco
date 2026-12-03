import { useQuery } from "@connectrpc/connect-query";
import { keepPreviousData } from "@tanstack/react-query";
import { GlobeIcon, SearchXIcon } from "lucide-react";
import { useEffect, useState } from "react";
import { functionalUpdate } from "@tanstack/react-table";
import { parseAsString, parseAsStringLiteral, useQueryStates } from "nuqs";
import type { JobRun } from "@gen/loco/deployment/v1/job_pb";
import { listJobRuns } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import {
	CellText,
	DataTable,
	DataTableColumnsMenu,
	useDataTable,
	type DataColumn,
} from "@/components/design/DataTable";
import { EmptyState } from "@/components/design/EmptyState";
import { ErrorState } from "@/components/design/ErrorState";
import { FilterMenu } from "@/components/design/FilterMenu";
import { Pager } from "@/components/design/Pager";
import { Section } from "@/components/design/Page";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { isManualJob } from "@/lib/job";
import { useLayout } from "@/lib/layout";
import { formatShortId, cn } from "@/lib/utils";
import { useShownPage } from "@/hooks/useTokenPage";
import { pageTokensParser, tokenPageLabel, tokenPager } from "@/lib/paging";
import { agoLabel, maybeTsMs, type TimePreferences } from "@/lib/time";
import { useJobTimePreferences } from "./useJobTime";

import { parseVisibility, type Visibility } from "@/pages/resource/BuildsTable";
import { OutcomeBadge } from "./OutcomeBadge";
import {
	ALL,
	OUTCOME_FILTERS,
	durationLabel,
	filterOutcomes,
	runDurationMs,
	triggerLabel,
	weekdayDateTime,
} from "./runs";

const PAGE_SIZES = [25, 50, 100];
const DEFAULT_PAGE_SIZE = 25;
const RUNS_POLL_MS = 10_000;

export const RUN_PARAMS = {
	run: parseAsString,
	outcome: parseAsStringLiteral(OUTCOME_FILTERS.map((f) => f.value)).withDefault(ALL),
	runRegion: parseAsString.withDefault(ALL),
	runPage: pageTokensParser,
};

/** The columns the table hides until the viewer adds them. */
const HIDDEN_RUN_COLUMNS = ["scheduled", "finished", "version"];

function timeCell(ms: number | undefined, nowMs: number, pref: TimePreferences) {
	return (
		<CellText
			text={ms === undefined ? "—" : `${weekdayDateTime(ms, pref)}, ${agoLabel(ms, nowMs)}`}
			className="font-mono text-[12.5px]"
		/>
	);
}

function columns(nowMs: number, pref: TimePreferences): DataColumn<JobRun>[] {
	return [
		{
			id: "id",
			header: "Run ID",
			size: 110,
			meta: { fit: true, primary: true },
			cell: ({ row }) => <span className="font-mono text-[12.5px]">{formatShortId(row.original.id)}</span>,
		},
		{
			id: "outcome",
			header: "Status",
			size: 120,
			meta: { fit: true },
			cell: ({ row }) => <OutcomeBadge outcome={row.original.outcome} attempts={row.original.attemptCount} />,
		},
		{
			id: "region",
			header: "Region",
			size: 110,
			meta: { fit: true },
			cell: ({ row }) => <CellText text={row.original.region} className="font-mono text-[12px] text-fg2" />,
		},
		{
			id: "trigger",
			header: "Trigger",
			size: 130,
			minSize: 130,
			meta: { grow: true },
			cell: ({ row }) => <CellText text={triggerLabel(row.original)} className="text-[12.5px] text-fg2" />,
		},
		{
			id: "scheduled",
			header: "Scheduled",
			size: 190,
			meta: { fit: true },
			cell: ({ row }) => timeCell(maybeTsMs(row.original.scheduledAt), nowMs, pref),
		},
		{
			id: "started",
			header: "Started",
			size: 190,
			meta: { fit: true },
			cell: ({ row }) =>
				timeCell(maybeTsMs(row.original.startedAt) ?? maybeTsMs(row.original.scheduledAt), nowMs, pref),
		},
		{
			id: "finished",
			header: "Finished",
			size: 190,
			meta: { fit: true },
			cell: ({ row }) => timeCell(maybeTsMs(row.original.finishedAt), nowMs, pref),
		},
		{
			id: "duration",
			header: "Duration",
			size: 96,
			minSize: 84,
			meta: { fit: true, align: "end" },
			cell: ({ row }) => {
				const ms = runDurationMs(row.original, nowMs);
				return <span className="font-mono text-[12px]">{ms === undefined ? "—" : durationLabel(ms)}</span>;
			},
		},
		{
			id: "attempts",
			header: "Attempts",
			size: 92,
			minSize: 88,
			meta: { fit: true, align: "end" },
			cell: ({ row }) => (
				<span className="font-mono text-[12px]">
					{row.original.attemptCount === 0 ? "—" : row.original.attemptCount}
				</span>
			),
		},
		{
			id: "exit",
			header: "Exit code",
			size: 92,
			minSize: 92,
			meta: { fit: true, align: "end" },
			cell: ({ row }) => {
				const code = row.original.exitCode;
				return (
					<span className={cn("font-mono text-[12px]", code !== undefined && code !== 0 && "text-bad-fg")}>
						{code ?? "—"}
					</span>
				);
			},
		},
		{
			id: "version",
			header: "Version",
			size: 110,
			meta: { fit: true },
			cell: ({ row }) => <span className="font-mono text-[12px]">{formatShortId(row.original.deploymentId)}</span>,
		},
		{
			id: "actions",
			header: ({ table }) => <DataTableColumnsMenu table={table} />,
			meta: { label: "Actions", pinEnd: true },
			enableHiding: false,
			cell: () => null,
		},
	];
}

/** The runs of a job, newest first, with an outcome filter and paging. */
export function JobRuns({
	resourceId,
	environmentId,
	regions,
	schedule,
	nowMs,
	onLoaded,
}: {
	/** Receives the ids of the runs on show, newest first. */
	onLoaded: (ids: readonly string[]) => void;
	resourceId: string;
	environmentId: string;
	regions: readonly string[];
	schedule: string;
	nowMs: number;
}) {
	const pref = useJobTimePreferences();
	const [state, setState] = useQueryStates(RUN_PARAMS, { history: "replace" });
	const shownRegion = regions.includes(state.runRegion) ? state.runRegion : ALL;
	const region = shownRegion === ALL ? "" : shownRegion;
	const [pageSize, setPageSize] = useState(DEFAULT_PAGE_SIZE);
	const request = { resourceId, environmentId, region, outcomes: filterOutcomes(state.outcome), pageSize };
	const listed = useQuery(
		listJobRuns,
		{ ...request, pageToken: state.runPage.at(-1) ?? "" },
		{ placeholderData: keepPreviousData, refetchInterval: RUNS_POLL_MS },
	);
	const pager = tokenPager(state.runPage, listed.data?.nextPageToken ?? "", (page) => void setState({ runPage: page }));
	const runs = listed.data?.runs ?? [];
	const idsKey = runs.map((run) => run.id).join(",");
	useEffect(() => {
		onLoaded(idsKey === "" ? [] : idsKey.split(","));
	}, [idsKey, onLoaded]);
	const shown = useShownPage(
		pager.page,
		tokenPageLabel(pager.page, pageSize, runs.length, undefined),
		listed.isPlaceholderData,
	);
	const [shownColumns, setShownColumns] = useLayout("tables.job.runs", parseVisibility);
	const columnVisibility: Visibility = {
		...Object.fromEntries(HIDDEN_RUN_COLUMNS.map((id) => [id, false])),
		...shownColumns,
	};
	const table = useDataTable("job-runs", {
		columns: columns(nowMs, pref),
		data: runs,
		getRowId: (run) => run.id,
		state: { columnVisibility },
		onColumnVisibilityChange: (updater) => {
			setShownColumns(functionalUpdate(updater, columnVisibility));
		},
	});
	const filtered = state.outcome !== ALL || region !== "";
	const regionOptions = [
		{ value: ALL, label: "All regions" },
		...regions.map((name) => ({ value: name, label: name })),
	];
	const filters = (
		<>
			<ToggleGroup
				variant="segmented"
				aria-label="Filter runs by result"
				className="max-w-full overflow-x-auto"
				value={[state.outcome]}
				onValueChange={(v: string[]) => {
					if (v[0] !== undefined) void setState({ outcome: v[0], runPage: null });
				}}
			>
				{OUTCOME_FILTERS.map((f) => (
					<ToggleGroupItem key={f.value} value={f.value}>
						{f.label}
					</ToggleGroupItem>
				))}
			</ToggleGroup>
			{regions.length > 1 && (
				<FilterMenu
					label="Region"
					icon={<GlobeIcon />}
					mono
					value={shownRegion}
					options={regionOptions}
					onChange={(next) => {
						void setState({ runRegion: next, runPage: null });
					}}
				/>
			)}
		</>
	);
	const emptyDescription = isManualJob(schedule)
		? "A run appears here when you press Run now."
		: "A run appears here when the schedule fires or you press Run now.";

	return (
		<Section filters={filters}>
			{listed.error === null ? (
				<>
					<DataTable
						table={table}
						label="Runs"
						loading={listed.isPending}
						onRowClick={(row) => void setState({ run: row.original.id })}
						rowAction="navigate"
						empty={
							<EmptyState icon={<SearchXIcon />} title={filtered ? "No runs match" : "No runs yet"}>
								{filtered ? "Try another result or region." : emptyDescription}
							</EmptyState>
						}
					/>
					<Pager
						{...pager}
						{...shown}
						total={runs.length}
						pageSizes={PAGE_SIZES}
						pageSize={pageSize}
						onPageSize={(size) => {
							setPageSize(size);
							void setState({ runPage: null });
						}}
					/>
				</>
			) : (
				<ErrorState error={listed.error} what="runs" rpc={listJobRuns} onRetry={listed.refetch} />
			)}
		</Section>
	);
}
