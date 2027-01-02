import { useQuery } from "@connectrpc/connect-query";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import type { Organization, OrgLimits } from "@gen/loco/org/v1/org_pb";
import type { Workspace } from "@gen/loco/workspace/v1/workspace_pb";

import { Badge } from "@/components/design/Badge";
import { LIMIT_TONE_TEXT } from "@/components/design/LimitedAction";
import { CellText, DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { useOpenInvitations } from "@/hooks/useOpenInvitations";
import { formatBinary } from "@/lib/bucket";
import { formatCount } from "@/lib/format";
import { limitTone, limitUsage, protoField, type LimitKey } from "@/lib/limits";
import { cn } from "@/lib/utils";

import { SettingsCard, SettingsSection } from "./parts";

type LimitRow = {
	key: LimitKey;
	label: string;
	per: string;
	/** The count against the limit, org-wide or in `where`; absent where nothing is counted. */
	used?: number | undefined;
	/** The workspace a per-workspace count is from. */
	where?: string | undefined;
	unit?: string;
};

interface Row {
	label: string;
	per: string;
	used: string;
	usedClass: string;
	value: string;
	custom: boolean;
	group: string | undefined;
}

function limitRow(row: LimitRow, limits: OrgLimits | undefined, group?: string): Row {
	const limit = limits?.limits?.[row.key];
	const tone = row.used === undefined ? null : limitTone(limitUsage(row.used, limit, row.label, ""));
	return {
		label: row.label,
		per: row.per,
		used: row.used === undefined ? "—" : `${formatCount(row.used)}${row.where === undefined ? "" : ` in ${row.where}`}`,
		usedClass: tone === null ? "text-fg2" : LIMIT_TONE_TEXT[tone],
		value: limit === undefined ? "—" : `${formatCount(limit)}${row.unit === undefined ? "" : ` ${row.unit}`}`,
		custom: limits?.overridden.includes(protoField(row.key)) === true,
		group,
	};
}

/** What every bucket of the organization stores together, as Loco last counted it, against its limit. */
function bucketStorageRow(limits: OrgLimits | undefined): Row {
	const gib = limits?.limits?.bucketStorageGib;
	const limit = gib === undefined || gib <= 0 ? undefined : gib * 2 ** 30;
	const used = limits === undefined ? undefined : Number(limits.bucketStorageBytes);
	const uncounted = limits?.uncountedBuckets ?? 0;
	const tone = used === undefined ? null : limitTone(limitUsage(used, limit, "bytes", ""));
	return {
		label: "Bucket storage",
		per: "Organization, every bucket together",
		used:
			used === undefined
				? "—"
				: `${formatBinary(used)}${uncounted === 0 ? "" : ` with ${formatCount(uncounted)} ${uncounted === 1 ? "bucket" : "buckets"} not counted`}`,
		usedClass: tone === null ? "text-fg2" : LIMIT_TONE_TEXT[tone],
		value: limit === undefined ? "—" : formatBinary(limit),
		custom: limits?.overridden.includes(protoField("bucketStorageGib")) === true,
		group: undefined,
	};
}

/** What the sizes of every volume of the organization add up to, against its limit. */
function volumeStorageRow(limits: OrgLimits | undefined): Row {
	const row: LimitRow = {
		key: "volumeStorageGib",
		label: "Volume storage",
		per: "Organization, every volume's size together",
		unit: "GiB",
		used: limits === undefined ? undefined : Number(limits.volumeSizeGib),
	};
	const counted = limitRow(row, limits);
	return row.used === undefined ? counted : { ...counted, used: `${formatCount(row.used)} GiB` };
}

const HISTORY = "History kept";

function retentionRow(label: string, per: string, value: string): Row {
	return { label, per, used: "—", usedClass: "text-fg2", value, custom: false, group: HISTORY };
}

const COLUMNS: DataColumn<Row>[] = [
	{
		id: "label",
		header: "Limit",
		size: 200,
		minSize: 100,
		meta: { primary: true, fit: true },
		cell: ({ row: { original: row } }) => <CellText text={row.label} />,
	},
	{
		id: "per",
		enableHiding: false,
		header: "Counted per",
		size: 200,
		minSize: 100,
		meta: { grow: true },
		cell: ({ row: { original: row } }) => <CellText text={row.per} className="text-fg2" />,
	},
	{
		id: "used",
		enableHiding: false,
		header: "In use",
		size: 110,
		minSize: 72,
		meta: { fit: true },
		cell: ({ row: { original: row } }) => <span className={cn("font-mono", row.usedClass)}>{row.used}</span>,
	},
	{
		id: "limit",
		enableHiding: false,
		header: "Limit",
		size: 160,
		minSize: 100,
		meta: { align: "end", fit: true },
		cell: ({ row: { original: row } }) => (
			<span className="inline-flex items-center justify-end gap-2 font-mono whitespace-nowrap">
				{row.value}
				{row.custom && (
					<Badge tone="info" size="sm" className="lim-tag">
						Custom
					</Badge>
				)}
			</span>
		),
	},
];

export function LimitsSection({
	org,
	limits,
	workspaceCount,
	memberCount,
	workspace,
}: {
	org: Organization;
	limits: OrgLimits | undefined;
	workspaceCount: number | undefined;
	memberCount: number | undefined;
	/** The workspace the page is in, whose per-workspace counts show beside their limits. */
	workspace: Workspace | undefined;
}) {
	const { data: config } = useQuery(getConfig, {});
	const retention = config?.historyRetention;
	const eventDays =
		retention?.events === undefined
			? undefined
			: (Number(retention.events.seconds) + retention.events.nanos / 1e9) / 86_400;
	const openInvitations = useOpenInvitations(org.id);
	const limitRows: LimitRow[] = [
		{ key: "workspacesPerOrg", label: "Workspaces", per: "Organization", used: workspaceCount },
		{ key: "membersPerOrg", label: "Members", per: "Organization", used: memberCount },
		{ key: "invitationsPerOrg", label: "Open invitations", per: "Organization", used: openInvitations },
		{
			key: "environmentsPerWorkspace",
			label: "Environments",
			per: "Workspace",
			used: workspace?.environmentCount,
			where: workspace?.name,
		},
		{
			key: "resourcesPerWorkspace",
			label: "Resources",
			per: "Workspace",
			used: workspace?.resourceCount,
			where: workspace?.name,
		},
		{
			key: "webhooksPerWorkspace",
			label: "Webhooks",
			per: "Workspace",
			used: workspace?.webhookCount,
			where: workspace?.name,
		},
		{ key: "concurrentBuildsPerOrg", label: "Builds running at once", per: "Organization" },
		{ key: "tokensPerEntity", label: "API tokens", per: "User, organization, workspace or resource" },
		{ key: "secretsPerEnvironment", label: "Secrets", per: "Environment" },
	];
	const rows: Row[] = [
		...limitRows.map((row) => limitRow(row, limits)),
		bucketStorageRow(limits),
		volumeStorageRow(limits),
		limitRow({ key: "maxVolumeSizeGib", label: "Largest volume", per: "Volume", unit: "GiB" }, limits),
		limitRow({ key: "deploymentHistory", label: "Deployments", per: "Resource, per environment" }, limits, HISTORY),
		limitRow({ key: "buildHistory", label: "Builds", per: "Resource" }, limits, HISTORY),
		limitRow({ key: "jobRunHistory", label: "Job runs", per: "Job, per environment" }, limits, HISTORY),
		retentionRow(
			"Build images",
			"Resource, plus images in use",
			retention === undefined
				? "—"
				: retention.buildImagesPerResource === 0
					? "Cleanup disabled"
					: formatCount(retention.buildImagesPerResource),
		),
		retentionRow(
			"Events and webhook deliveries",
			"Organization",
			eventDays === undefined
				? "—"
				: `${new Intl.NumberFormat(undefined, { maximumSignificantDigits: 9 }).format(eventDays)} days`,
		),
		limitRow({ key: "logRetentionDays", label: "Logs", per: "Organization", unit: "days" }, limits, HISTORY),
		limitRow({ key: "traceRetentionDays", label: "Traces", per: "Organization", unit: "days" }, limits, HISTORY),
		limitRow({ key: "metricRetentionDays", label: "Metrics", per: "Organization", unit: "days" }, limits, HISTORY),
		limitRow(
			{ key: "expiredTokenRetentionDays", label: "Expired API tokens", per: "Organization", unit: "days" },
			limits,
			HISTORY,
		),
	];
	const table = useDataTable("limits", {
		columns: COLUMNS,
		data: rows,
		getRowId: (row) => row.label,
	});
	return (
		<SettingsSection id="s-lim" title="Limits">
			<SettingsCard>
				<DataTable table={table} label="Limits" groupBy={(row) => row.group} />
			</SettingsCard>
		</SettingsSection>
	);
}
