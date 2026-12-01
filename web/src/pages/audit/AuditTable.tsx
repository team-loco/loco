import { useTimePreferences } from "@/lib/use-time-preferences";
import { CpuIcon, KeyRoundIcon, ServerIcon } from "lucide-react";

import { ColumnPicker, RemoveColumnButton } from "@/components/design/ColumnPicker";
import { CopyButton } from "@/components/design/CopyButton";
import { CellText, DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { useLayout } from "@/lib/layout";
import { agoLabel, formatClock } from "@/lib/time";
import { cn, formatShortId } from "@/lib/utils";
import { MemberAvatar } from "@/pages/team/MemberAvatar";

import { dayLabel, type AuditRow } from "./model";
import { Badge } from "@/components/design/Badge";
import { OperatorTag } from "./OperatorTag";

function ActorBadge({ row }: { row: AuditRow }) {
	const { actorType, actorEmail } = row.event;
	if (actorType === "user") {
		return <MemberAvatar name={row.actor.name} email={actorEmail} avatarUrl="" className="size-6" />;
	}
	const Icon = actorType === "api_token" ? KeyRoundIcon : actorType === "agent" ? ServerIcon : CpuIcon;
	return (
		<span className="flex size-6 shrink-0 items-center justify-center rounded-[6px] border border-line bg-background text-fg2">
			<Icon className="size-3" />
		</span>
	);
}

function TextCell({ text }: { text: string }) {
	return (
		<CellText
			text={text === "" ? "—" : text}
			className={cn("font-mono text-[12px]", text === "" ? "text-fg3" : "text-fg2")}
		/>
	);
}

function IdCell({ id, label }: { id: string; label: string }) {
	if (id === "") return <TextCell text="" />;
	return (
		<span className="flex min-w-0 items-center gap-1 font-mono text-[12px] text-fg2">
			<CellText text={formatShortId(id)} />
			<CopyButton text={id} name={`Copy ${label}`} toastText={`Copied ${label}`} />
		</span>
	);
}

/** Columns a viewer can add or remove; each reads a field every event carries. */
const EXTRA_COLUMNS = [
	{
		key: "eventId",
		label: "Event ID",
		width: 120,
		cell: (row: AuditRow) => <IdCell id={row.event.id} label="event ID" />,
	},
	{ key: "target", label: "Target", width: 160, cell: (row: AuditRow) => <TextCell text={row.detail} /> },
	{ key: "workspace", label: "Workspace", width: 160, cell: (row: AuditRow) => <TextCell text={row.workspace} /> },
	{ key: "resource", label: "Resource", width: 160, cell: (row: AuditRow) => <TextCell text={row.resource} /> },
	{
		key: "environment",
		label: "Environment",
		width: 140,
		cell: (row: AuditRow) => <TextCell text={row.environment} />,
	},
	{
		key: "requestId",
		label: "Request ID",
		width: 130,
		cell: (row: AuditRow) => <IdCell id={row.event.requestId} label="request ID" />,
	},
];

const DEFAULT_EXTRA_COLUMNS = ["eventId", "target"];

/** Removable columns placed between the fixed ones: Time, Event ID, Event, Target, Actor. The rest follow Actor. */
const INLINE_COLUMNS = ["eventId", "target"];

function parseExtraColumns(value: unknown): string[] {
	if (!Array.isArray(value)) return DEFAULT_EXTRA_COLUMNS;
	return EXTRA_COLUMNS.filter((c) => value.includes(c.key)).map((c) => c.key);
}

function auditColumns(
	nowMs: number,
	extra: string[],
	onExtra: (next: string[]) => void,
	showOrg: boolean,
): DataColumn<AuditRow>[] {
	const shown = (columns: typeof EXTRA_COLUMNS) =>
		columns
			.filter((c) => extra.includes(c.key))
			.map((c): DataColumn<AuditRow> => ({
				id: c.key,
				header: () => (
					<>
						<span className="truncate">{c.label}</span>
						<RemoveColumnButton
							label={c.label}
							onRemove={() => {
								onExtra(extra.filter((x) => x !== c.key));
							}}
						/>
					</>
				),
				size: c.width,
				minSize: 90,
				maxSize: 640,
				cell: ({ row }) => c.cell(row.original),
			}));
	return [
		{
			id: "time",
			header: "Time",
			size: 120,
			minSize: 90,
			maxSize: 640,
			cell: ({ row }) => <AuditTime row={row.original} nowMs={nowMs} />,
		},
		...shown(EXTRA_COLUMNS.filter((c) => c.key === INLINE_COLUMNS[0])),
		{
			id: "event",
			header: "Event",
			size: 200,
			minSize: 90,
			maxSize: 640,
			meta: { grow: true },
			cell: ({ row: { original: row } }) => (
				<span className="flex min-w-0 items-baseline gap-2">
					<span className="min-w-0 truncate font-mono text-[12.5px]">{row.event.type}</span>
					<span className="min-w-0 truncate text-fg3">({row.label})</span>
					{row.outcome !== null && (
						<Badge
							tone={row.outcome.tone}
							size="sm"
							data-slot="outcome"
							title={row.outcome.reason}
							className="shrink-0"
						>
							{row.outcome.label}
						</Badge>
					)}
				</span>
			),
		},
		...shown(EXTRA_COLUMNS.filter((c) => c.key === INLINE_COLUMNS[1])),
		{
			id: "actor",
			header: "Actor",
			size: 220,
			minSize: 90,
			maxSize: 640,
			cell: ({ row: { original: row } }) => (
				<span className="flex min-w-0 items-center gap-[9px]">
					<ActorBadge row={row} />
					<span className="flex min-w-0 flex-col leading-[1.3]">
						<span className="flex min-w-0 items-center gap-1.5">
							<CellText text={row.actor.name} />
							{row.event.actedAsOperator && <OperatorTag />}
						</span>
						<CellText
							text={[row.credential, row.actor.detail].filter((part) => part !== "").join(" · ")}
							className="text-[11.5px] text-fg3"
						/>
					</span>
				</span>
			),
		},
		...(showOrg
			? [
					{
						id: "org",
						header: "Organization",
						size: 180,
						minSize: 90,
						maxSize: 640,
						cell: ({ row: { original: row } }) => (
							<CellText
								text={row.org}
								className={row.event.orgId === "" ? "text-fg3" : "font-mono text-[12px] text-fg2"}
							/>
						),
					} satisfies DataColumn<AuditRow>,
				]
			: []),
		...shown(EXTRA_COLUMNS.filter((c) => !INLINE_COLUMNS.includes(c.key))),
		{
			id: "actions",
			header: () => (
				<ColumnPicker
					label="Add column"
					columns={extra}
					onColumns={onExtra}
					options={EXTRA_COLUMNS.map((c) => ({ key: c.key, label: c.label }))}
				/>
			),
			size: 36,
			meta: { label: "Add column", pinEnd: true },
			cell: () => null,
		},
	];
}

function AuditTime({ row, nowMs }: { row: AuditRow; nowMs: number }) {
	const timePref = useTimePreferences();
	return (
		<span className="font-mono text-[12px] text-fg2" title={agoLabel(row.ms, nowMs)}>
			{formatClock(row.ms, false, timePref)}
		</span>
	);
}

export function AuditTable({
	rows,
	highlightAfter,
	loading,
	selectedId,
	nowMs,
	showOrg = false,
	onSelect,
}: {
	rows: readonly AuditRow[];
	highlightAfter?: bigint | undefined;
	loading: boolean;
	selectedId: string | null;
	nowMs: number;
	showOrg?: boolean;
	onSelect: (id: string) => void;
}) {
	const timePref = useTimePreferences();
	const [extra, setExtra] = useLayout("tables.auditX", parseExtraColumns);
	const table = useDataTable("audit", {
		columns: auditColumns(nowMs, extra, setExtra, showOrg),
		data: rows,
		getRowId: (row) => row.event.id,
	});
	return (
		<DataTable
			table={table}
			label="Audit events"
			band
			className="[--row-h:48px] [&_td]:py-1.5"
			loading={loading}
			activeRowId={selectedId}
			onRowClick={(row) => {
				onSelect(row.id);
			}}
			groupBy={(row) => dayLabel(row.ms, nowMs, timePref)}
			rowClassName={(row) =>
				cn(
					"data-[state=selected]:[--row-tint:var(--background)]!",
					highlightAfter !== undefined &&
						row.original.event.seq > highlightAfter &&
						"motion-safe:animate-[audit-event-in_2s_ease-out]",
				)
			}
		/>
	);
}
