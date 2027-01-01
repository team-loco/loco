import type { JobRun, JobRunAttempt } from "@gen/loco/deployment/v1/job_pb";

import { CellText, type DataColumn, DataTable, useDataTable } from "@/components/design/DataTable";
import { formatDuration } from "@/lib/time";
import { cn } from "@/lib/utils";

import { OutcomeBadge } from "./OutcomeBadge";
import { attemptDurationMs, attemptEndReason, attemptOutcome } from "./runs";

function attemptColumns(run: JobRun, nowMs: number): DataColumn<JobRunAttempt>[] {
	return [
		{
			id: "attempt",
			header: "Attempt",
			size: 80,
			meta: { fit: true, primary: true },
			cell: ({ row }) => <span className="font-mono text-[12.5px] text-fg3">#{row.index + 1}</span>,
		},
		{
			id: "status",
			header: "Status",
			size: 100,
			meta: { fit: true },
			cell: ({ row }) => <OutcomeBadge outcome={attemptOutcome(row.original)} />,
		},
		{
			id: "duration",
			header: "Duration",
			size: 90,
			meta: { fit: true, align: "end" },
			cell: ({ row }) => {
				const took = attemptDurationMs(row.original, run, nowMs);
				return (
					<span className="font-mono text-[12px] text-fg2">
						{took === undefined ? "—" : formatDuration(took, { seconds: true })}
					</span>
				);
			},
		},
		{
			id: "reason",
			header: "Reason",
			size: 160,
			minSize: 96,
			meta: { grow: true },
			cell: ({ row }) => {
				const reason = attemptEndReason(row.original);
				if (reason === undefined) return <span className="text-fg3">—</span>;
				return (
					<CellText
						text={reason}
						className="min-w-0 cursor-default rounded-sm text-left text-[12.5px] text-fg2 outline-none focus-visible:ring-2 focus-visible:ring-ring"
						render={<button type="button" />}
					/>
				);
			},
		},
		{
			id: "exit",
			header: "Exit code",
			size: 96,
			meta: { fit: true, align: "end" },
			cell: ({ row }) => {
				const code = row.original.exitCode;
				return (
					<span className={cn("font-mono text-[12px]", code !== undefined && code !== 0 ? "text-bad-fg" : "text-fg3")}>
						{code ?? "—"}
					</span>
				);
			},
		},
	];
}

/** The attempts of one run, oldest first, with how each ended. */
export function AttemptsTable({ run, nowMs }: { run: JobRun; nowMs: number }) {
	const table = useDataTable("job-run-attempts", {
		data: run.attempts,
		columns: attemptColumns(run, nowMs),
		getRowId: (attempt) => attempt.podName,
		enableSorting: false,
	});
	return <DataTable table={table} label="Attempts" />;
}
