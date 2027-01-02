import { create } from "@bufbuild/protobuf";
import { FieldMaskSchema } from "@bufbuild/protobuf/wkt";
import { useMutation, useQuery } from "@connectrpc/connect-query";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import { CountLimitsSchema } from "@gen/loco/config/v1/config_pb";
import { getOrgLimits } from "@gen/loco/org/v1/org-OrgService_connectquery";
import { setOrgLimits } from "@gen/loco/admin/v1/org-OrgAdminService_connectquery";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { PartialError } from "@/components/design/ErrorState";
import { Badge } from "@/components/design/Badge";
import { CellText, DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { DropdownMenuItem } from "@/components/design/DropdownMenu";
import { Field } from "@/components/design/Field";
import { Input } from "@/components/design/Input";
import { Section } from "@/components/design/Page";
import { RowMenu } from "@/components/design/RowMenu";
import { toastConnectError } from "@/lib/error-handler";
import { formatCount } from "@/lib/format";
import { protoField, type LimitKey } from "@/lib/limits";
import { toast } from "@/lib/toast";

import { ReasonDialog } from "./ReasonDialog";
import { refreshOrgs, SystemTime } from "./shared";
import { useHeldReads } from "@/hooks/useHeldError";

interface LimitRow {
	key: LimitKey;
	label: string;
	unit?: string;
}

/** The limits an organization can override. */
const LIMITS: LimitRow[] = [
	{ key: "workspacesPerOrg", label: "Workspaces per organization" },
	{ key: "membersPerOrg", label: "Members per organization" },
	{ key: "invitationsPerOrg", label: "Open invitations per organization" },
	{ key: "environmentsPerWorkspace", label: "Environments per workspace" },
	{ key: "previewsPerWorkspace", label: "Preview environments per workspace" },
	{ key: "resourcesPerWorkspace", label: "Resources per workspace" },
	{ key: "webhooksPerWorkspace", label: "Webhooks per workspace" },
	{ key: "concurrentBuildsPerOrg", label: "Concurrent builds per organization" },
	{ key: "tokensPerEntity", label: "API tokens per user, organization, workspace or resource" },
	{ key: "secretsPerEnvironment", label: "Secrets per environment" },
	{ key: "bucketStorageGib", label: "Bucket storage per organization", unit: "GiB" },
	{ key: "volumeStorageGib", label: "Volume storage per organization", unit: "GiB" },
	{ key: "maxVolumeSizeGib", label: "Largest volume", unit: "GiB" },
	{ key: "deploymentHistory", label: "Deployments kept per resource and environment" },
	{ key: "buildHistory", label: "Builds kept per resource" },
	{ key: "jobRunHistory", label: "Job runs kept per job and environment" },
	{ key: "logRetentionDays", label: "Log retention", unit: "days" },
	{ key: "traceRetentionDays", label: "Trace retention", unit: "days" },
	{ key: "metricRetentionDays", label: "Metric retention", unit: "days" },
	{ key: "expiredTokenRetentionDays", label: "Expired API tokens kept", unit: "days" },
];

interface Row extends LimitRow {
	value: number;
	fallback: number | undefined;
	overridden: boolean;
}

function amount(value: number | undefined, unit: string | undefined): string {
	if (value === undefined) return "—";
	return unit === undefined ? formatCount(value) : `${formatCount(value)} ${unit}`;
}

/** The largest value of an int32 limit. */
const MAX_LIMIT = 2_147_483_647;

type Change = { row: Row; kind: "override" | "default" };

function columns(admin: boolean, onChange: (change: Change) => void): DataColumn<Row>[] {
	return [
		{
			id: "label",
			header: "Limit",
			size: 320,
			minSize: 160,
			meta: { grow: true, primary: true },
			cell: ({ row: { original: r } }) => <CellText text={r.label} />,
		},
		{
			id: "value",
			header: "Value",
			size: 130,
			minSize: 90,
			meta: { align: "end", cellClassName: "font-mono text-[12.5px]" },
			cell: ({ row: { original: r } }) => amount(r.value, r.unit),
		},
		{
			id: "source",
			header: "Set by",
			size: 190,
			minSize: 130,
			cell: ({ row: { original: r } }) =>
				r.overridden ? (
					<Badge tone="info" size="sm">
						Override
					</Badge>
				) : (
					<span className="text-fg3">Install default</span>
				),
		},
		{
			id: "default",
			header: "Install default",
			size: 140,
			minSize: 100,
			meta: { hideOnMobile: true, align: "end", cellClassName: "font-mono text-[12.5px] text-fg3" },
			cell: ({ row: { original: r } }) => amount(r.fallback, r.unit),
		},
		...(admin
			? [
					{
						id: "menu",
						meta: { pinEnd: true, label: "Actions" },
						cell: ({ row: { original: r } }: { row: { original: Row } }) => (
							<RowMenu label={`Actions for ${r.label}`}>
								<DropdownMenuItem
									onClick={() => {
										onChange({ row: r, kind: "override" });
									}}
								>
									{r.overridden ? "Change override" : "Override"}
								</DropdownMenuItem>
								{r.overridden && (
									<DropdownMenuItem
										onClick={() => {
											onChange({ row: r, kind: "default" });
										}}
									>
										Return to install default
									</DropdownMenuItem>
								)}
							</RowMenu>
						),
					} satisfies DataColumn<Row>,
				]
			: []),
	];
}

function ChangeDialog({ orgId, change, onClose }: { orgId: string; change: Change; onClose: () => void }) {
	const queryClient = useQueryClient();
	const save = useMutation(setOrgLimits);
	const [text, setText] = useState("");
	const { row } = change;
	const overriding = change.kind === "override";
	const value = Number(text);
	const valid = Number.isInteger(value) && value >= 1 && value <= MAX_LIMIT;

	const submit = async (reason: string) => {
		const limits = create(CountLimitsSchema);
		limits[row.key] = overriding ? value : 0;
		try {
			await save.mutateAsync({
				orgId,
				limits,
				updateMask: create(FieldMaskSchema, { paths: [protoField(row.key)] }),
				reason,
			});
			toast(
				overriding
					? `Overrode ${row.label.toLowerCase()}`
					: `Returned ${row.label.toLowerCase()} to the install default`,
			);
			onClose();
			await refreshOrgs(queryClient);
		} catch (err) {
			toastConnectError(err, "Failed to change the limit");
		}
	};

	return (
		<ReasonDialog
			open
			title={
				overriding ? `Override ${row.label.toLowerCase()}` : `Return ${row.label.toLowerCase()} to the install default`
			}
			description={
				overriding
					? `The install default is ${amount(row.fallback, row.unit)}. The override applies to this organization only.`
					: `The organization uses the install default of ${amount(row.fallback, row.unit)} again.`
			}
			confirmLabel={overriding ? "Override limit" : "Return to default"}
			canSubmit={!overriding || valid}
			pending={save.isPending}
			onSubmit={(reason) => {
				void submit(reason);
			}}
			onClose={onClose}
		>
			{overriding && (
				<Field
					label={row.unit === undefined ? "New limit" : `New limit (${row.unit})`}
					error={text !== "" && !valid ? `Enter a whole number from 1 to ${formatCount(MAX_LIMIT)}.` : undefined}
				>
					<Input
						type="number"
						min={1}
						max={MAX_LIMIT}
						step={1}
						value={text}
						onChange={(e) => {
							setText(e.target.value);
						}}
					/>
				</Field>
			)}
		</ReasonDialog>
	);
}

/** The organization's limits with where each value comes from; admins override them. */
export function OrgLimitsSection({ orgId, admin }: { orgId: string; admin: boolean }) {
	const limits = useQuery(getOrgLimits, { orgId });
	const config = useQuery(getConfig, {});
	const [change, setChange] = useState<Change | null>(null);
	const current = limits.data?.limits;
	const rows: Row[] = LIMITS.map((l) => ({
		...l,
		value: current?.limits?.[l.key] ?? 0,
		fallback: config.data?.countLimits?.[l.key],
		overridden: current?.overridden.includes(protoField(l.key)) === true,
	}));
	const table = useDataTable("system-org-limits", {
		columns: columns(admin, setChange),
		data: rows,
		getRowId: (r) => r.key,
	});
	const failure = useHeldReads([limits, config]);
	const changedAt = current?.reason === "" ? undefined : current?.updatedAt;
	return (
		<Section
			title="Limits"
			meta={
				changedAt === undefined ? undefined : (
					<>
						Latest change: {current?.reason}, <SystemTime ts={changedAt} />
					</>
				)
			}
		>
			{failure !== null ? (
				<div className="p-3">
					<PartialError
						title="Couldn’t load the limits"
						error={failure}
						onRetry={async () => await Promise.all([limits.refetch(), config.refetch()])}
					/>
				</div>
			) : (
				<DataTable table={table} label="Limits" loading={limits.isPending || config.isPending} />
			)}
			{change !== null && (
				<ChangeDialog
					key={`${change.kind}:${change.row.key}`}
					orgId={orgId}
					change={change}
					onClose={() => {
						setChange(null);
					}}
				/>
			)}
		</Section>
	);
}
