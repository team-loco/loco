import { createConnectQueryKey, useMutation, useQuery } from "@connectrpc/connect-query";
import { type Environment } from "@gen/loco/environment/v1/environment_pb";
import {
	deleteEnvironment,
	listEnvironments,
} from "@gen/loco/environment/v1/environment-EnvironmentService_connectquery";
import { listSecrets } from "@gen/loco/secret/v1/secret-SecretService_connectquery";
import { useQueryClient } from "@tanstack/react-query";
import { BoxIcon, LockIcon, PencilIcon, PlusIcon, Trash2Icon } from "lucide-react";
import { type ReactNode, useState } from "react";
import { Link } from "react-router";

import { Button } from "@/components/design/Button";
import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { CellText, type DataColumn, DataTable, useDataTable } from "@/components/design/DataTable";
import { PartialError } from "@/components/design/ErrorState";
import { withCode } from "@/components/design/InlineCode";
import { LimitedAction, LimitUsageCount } from "@/components/design/LimitedAction";
import { Skeleton } from "@/components/design/Skeleton";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";
import { useEnvironmentCreateBlock } from "@/hooks/useEnvironmentCreateBlock";
import { useHeldRead } from "@/hooks/useHeldError";
import { useHeldWhileClosed } from "@/hooks/useHeldWhileClosed";
import { useVolumeRetention } from "@/hooks/useVolumeRetention";
import { toastConnectError } from "@/lib/error-handler";
import { standardEnvironments } from "@/lib/previews";
import { resourcesPath, secretsPath, withEnv } from "@/lib/routes";
import { toast } from "@/lib/toast";

import { deleteDescription } from "./environments";
import { EnvironmentDialog } from "./EnvironmentDialog";
import { SettingsCard, SettingsSection } from "./parts";

function environmentColumns({
	orgId,
	workspaceId,
	canWrite,
	workspaceName,
	deleteBlocked,
	onEdit,
	onDelete,
}: {
	orgId: string;
	workspaceId: string;
	canWrite: boolean;
	workspaceName: string;
	deleteBlocked: (env: Environment) => string | null;
	onEdit: (env: Environment) => void;
	onDelete: (env: Environment) => void;
}): DataColumn<Environment>[] {
	return [
		{
			id: "name",
			header: "Name",
			size: 110,
			minSize: 100,
			meta: { primary: true, grow: true },
			cell: ({ row: { original: env } }) => <CellText text={env.name} className="text-[13px]" />,
		},
		{
			id: "description",
			header: "Description",
			size: 300,
			minSize: 100,
			meta: { hideOnMobile: true },
			cell: ({ row: { original: env } }) =>
				(env.description ?? "") === "" ? (
					<span className="text-fg4">—</span>
				) : (
					<CellText text={env.description ?? ""} className="text-[12.5px] text-fg2" />
				),
		},
		{
			id: "actions",
			minSize: 100,
			enableResizing: false,
			meta: { pinEnd: true, label: "Actions" },
			cell: ({ row: { original: env } }) => {
				const blocked = deleteBlocked(env);
				const button = (
					<Button
						variant="ghost"
						size="icon-sm"
						aria-label={`Delete ${env.name}`}
						disabled={blocked !== null}
						onClick={() => {
							onDelete(env);
						}}
					>
						<Trash2Icon />
					</Button>
				);
				return (
					<span className="flex items-center gap-2">
						<ManageLink to={withEnv(resourcesPath(orgId, workspaceId), env.slug)} icon={<BoxIcon />}>
							Manage resources
						</ManageLink>
						<ManageLink to={withEnv(secretsPath(orgId, workspaceId), env.slug)} icon={<LockIcon />}>
							Manage secrets
						</ManageLink>
						<span className="ml-1 flex gap-0.5">
							<Button
								variant="ghost"
								size="icon-sm"
								aria-label={`Edit ${env.name}`}
								disabled={!canWrite}
								title={canWrite ? undefined : `Requires Write on ${workspaceName}`}
								onClick={() => {
									onEdit(env);
								}}
							>
								<PencilIcon />
							</Button>
							{blocked === null ? (
								button
							) : (
								<Tooltip>
									<TooltipTrigger render={<span className="inline-flex" />}>{button}</TooltipTrigger>
									<TooltipContent>{blocked}</TooltipContent>
								</Tooltip>
							)}
						</span>
					</span>
				);
			},
		},
	];
}

function ManageLink({ to, icon, children }: { to: string; icon: ReactNode; children: string }) {
	return (
		<Button variant="outline" size="sm" className="h-7 max-md:hidden" nativeButton={false} render={<Link to={to} />}>
			{icon}
			{children}
		</Button>
	);
}

export function EnvironmentsSection({
	orgId,
	workspaceId,
	workspaceName,
	canWrite,
	canAdmin,
}: {
	orgId: string;
	workspaceId: string;
	workspaceName: string;
	canWrite: boolean;
	canAdmin: boolean;
}) {
	const queryClient = useQueryClient();
	const retention = useVolumeRetention();
	const envsQuery = useQuery(listEnvironments, { workspaceId });
	const envsError = useHeldRead(envsQuery);
	const unknown = envsError !== null && envsQuery.data === undefined;
	const remove = useMutation(deleteEnvironment);
	const [editing, setEditing] = useState<Environment | "new" | null>(null);
	const [deleting, setDeleting] = useState<Environment | null>(null);
	const lastDeleted = useHeldWhileClosed(deleting, deleting !== null);
	const secretsQuery = useQuery(listSecrets, { environmentId: deleting?.id ?? "" }, { enabled: deleting !== null });

	// Previews have their own page, and the environment limit does not count them.
	const environments = standardEnvironments(envsQuery.data?.environments ?? []);
	const { usage, blocked: createBlocked } = useEnvironmentCreateBlock(
		orgId,
		workspaceName,
		canWrite,
		envsQuery.data === undefined ? null : environments.length,
	);
	const envsKey = createConnectQueryKey({ schema: listEnvironments, input: { workspaceId }, cardinality: "finite" });
	const permissionNote = !canWrite
		? withCode`Requires Write on ${workspaceName} to add or edit environments.`
		: !canAdmin
			? withCode`Requires Admin on ${workspaceName} to delete environments.`
			: null;

	const deleteBlocked = (env: Environment): string | null => {
		if (!canAdmin) return `Requires Admin on ${workspaceName}`;
		if (env.deletable) return null;
		const count = Number(env.deployedResourceCount);
		const held = count === 1 ? "service, job, volume or bucket" : "services, jobs, volumes or buckets";
		const deleted = retention === undefined ? "" : `. A deleted volume counts for ${retention}.`;
		return `${env.name} still has ${count.toString()} ${held}${deleted}`;
	};

	const table = useDataTable("environments", {
		data: environments,
		getRowId: (env) => env.id,
		columns: environmentColumns({
			orgId,
			workspaceId,
			canWrite,
			workspaceName,
			deleteBlocked,
			onEdit: setEditing,
			onDelete: setDeleting,
		}),
	});

	const confirmDelete = (env: Environment) => {
		remove.mutate(
			{ environmentId: env.id },
			{
				onSuccess: () => {
					toast.success(withCode`Deleted ${env.name}`);
					setDeleting(null);
					void queryClient.invalidateQueries({ queryKey: envsKey });
				},
				onError: (err) => {
					toastConnectError(err, "Failed to delete environment");
				},
			},
		);
	};

	return (
		<SettingsSection
			title="Environments"
			count={usage === null ? undefined : <LimitUsageCount usage={usage} />}
			actions={
				<LimitedAction reason={createBlocked}>
					<Button
						variant="outline"
						size="sm"
						disabled={createBlocked !== null}
						onClick={() => {
							setEditing("new");
						}}
					>
						<PlusIcon />
						New environment
					</Button>
				</LimitedAction>
			}
		>
			{envsError !== null && (
				<PartialError title="Couldn’t load environments" error={envsError} onRetry={envsQuery.refetch} />
			)}
			<SettingsCard>
				{unknown ? null : envsQuery.isPending ? (
					<div className="flex flex-col gap-2 px-5 py-3">
						<Skeleton className="h-9 w-full" />
						<Skeleton className="h-9 w-full" />
					</div>
				) : environments.length === 0 ? (
					<div className="px-5 py-7 text-fg3">No environments yet.</div>
				) : (
					<DataTable table={table} label="Environments" />
				)}
				{permissionNote !== null && (
					<p className="m-0 mx-3 border-t border-line2 pt-3 pb-3 text-[12.5px] text-fg3">{permissionNote}</p>
				)}
			</SettingsCard>

			<EnvironmentDialog
				environments={environments}
				workspaceId={workspaceId}
				workspaceName={workspaceName}
				editing={editing}
				onClose={() => {
					setEditing(null);
				}}
			/>

			<ConfirmDialog
				open={deleting !== null}
				title={withCode`Delete ${lastDeleted?.name ?? ""}?`}
				description={deleteDescription(
					workspaceName,
					secretsQuery.isSuccess ? secretsQuery.data.secrets.map((secret) => secret.name) : null,
				)}
				confirmLabel="Delete environment"
				pendingLabel="Deleting…"
				pending={remove.isPending}
				onConfirm={() => {
					if (deleting !== null) confirmDelete(deleting);
				}}
				onClose={() => {
					setDeleting(null);
				}}
			/>
		</SettingsSection>
	);
}
