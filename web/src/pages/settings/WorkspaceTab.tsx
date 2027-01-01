import { useHeldRead } from "@/hooks/useHeldError";
import { charCount, clampChars } from "@/lib/characters";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { callUnaryMethod, useMutation, useQuery, useTransport } from "@connectrpc/connect-query";
import type { Workspace } from "@gen/loco/workspace/v1/workspace_pb";
import type { User } from "@gen/loco/org/v1/org_pb";
import {
	deleteWorkspace,
	getWorkspace,
	listOrgWorkspaces,
	updateWorkspace,
} from "@gen/loco/workspace/v1/workspace-WorkspaceService_connectquery";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useNavigate } from "react-router";
import { toast } from "@/lib/toast";

import { ConfirmDeleteDialog } from "@/components/design/ConfirmDeleteDialog";
import { CopyId } from "@/components/design/CopyId";
import { DangerZone } from "@/components/design/DangerZone";
import { ErrorState } from "@/components/design/ErrorState";
import { Field } from "@/components/design/Field";
import { Input } from "@/components/design/Input";
import { SaveBar } from "@/components/design/SaveBar";
import { Skeleton } from "@/components/design/Skeleton";
import { Textarea } from "@/components/design/Textarea";
import { toastConnectError } from "@/lib/error-handler";
import { pluralize } from "@/lib/format";
import { workspacePath } from "@/lib/routes";
import { userLabel } from "@/lib/user";

import { EnvironmentsSection } from "./EnvironmentsSection";
import { KeyValues, SettingsCard, SettingsSection } from "./parts";
import { RetentionSection } from "./RetentionSection";
import { InlineCode, withCode } from "@/components/design/InlineCode";
import { formatDate, maybeTsMs } from "@/lib/time";

const MAX_NAME = 63;
const MAX_DESCRIPTION = 256;

/** The fields the person edited. */
export interface WorkspaceDraft {
	name?: string | undefined;
	description?: string | undefined;
}

/** The fields of a draft that differ from the saved workspace, or null when none do. */
export function workspaceEdits(draft: WorkspaceDraft | null, saved: Workspace | undefined): WorkspaceDraft | null {
	if (draft === null || saved === undefined) return null;
	const name = draft.name === saved.name ? undefined : draft.name;
	const description = draft.description === saved.description ? undefined : draft.description;
	return name === undefined && description === undefined ? null : { name, description };
}

export function WorkspaceTab({
	orgId,
	workspaceId,
	users,
	canWrite,
	canAdmin,
	draft,
	onDraft,
}: {
	orgId: string;
	workspaceId: string;
	users: User[];
	canWrite: boolean;
	canAdmin: boolean;
	draft: WorkspaceDraft | null;
	onDraft: (draft: WorkspaceDraft | null) => void;
}) {
	const timePref = useTimePreferences();
	const navigate = useNavigate();
	const queryClient = useQueryClient();
	const transport = useTransport();
	const query = useQuery(getWorkspace, { workspaceId });
	const { data, isLoading, refetch } = query;
	const error = useHeldRead(query);
	const update = useMutation(updateWorkspace);
	const remove = useMutation(deleteWorkspace);

	const [deleteOpen, setDeleteOpen] = useState(false);

	const ws = data?.workspace;
	if (isLoading && error === null) return <SettingsSkeleton />;
	if (!ws) return <ErrorState error={error} what="settings" rpc={getWorkspace} onRetry={refetch} />;

	const current = { name: draft?.name ?? ws.name, description: draft?.description ?? ws.description };
	const nameT = current.name.trim();
	const dirty = workspaceEdits(draft, ws) !== null;
	const edit = (fields: WorkspaceDraft) => {
		onDraft(workspaceEdits({ ...draft, ...fields }, ws));
	};
	const nameErr = nameT === "" || nameT.length > MAX_NAME ? `Use 1–${MAX_NAME.toString()} characters.` : null;
	const shownErr = dirty ? nameErr : null;
	const creator = users.find((u) => u.id === ws.createdBy);
	const createdDay = formatDate(maybeTsMs(ws.createdAt), timePref);
	const created = creator ? `${createdDay} by ${userLabel(creator)}` : createdDay;

	const nRes = ws.resourceCount;
	const hasRes = (nRes ?? 0) > 0;
	const resLabel = nRes === undefined ? "—" : nRes.toString();
	const subtitle = hasRes ? (
		<>
			Delete the {resLabel} {nRes === 1 ? "resource" : "resources"} in <InlineCode>{ws.name}</InlineCode> first.
		</>
	) : (
		`${resLabel} resources, ${pluralize(ws.memberCount ?? 0, "member")} with direct access`
	);
	const blockedReason = !canAdmin
		? `Requires Admin on ${ws.name}`
		: nRes === undefined
			? "Checking for resources"
			: hasRes
				? "Workspace still has resources"
				: null;

	const save = () => {
		if (nameErr !== null || update.isPending) return;
		update.mutate(
			{ workspaceId: ws.id, name: draft?.name === undefined ? undefined : nameT, description: draft?.description },
			{
				onSuccess: () => {
					onDraft(null);
					toast.success("Saved");
					void queryClient.invalidateQueries();
				},
				onError: (err) => {
					toastConnectError(err, "Failed to update workspace");
				},
			},
		);
	};

	const confirmDelete = () => {
		remove.mutate(
			{ workspaceId: ws.id },
			{
				onSuccess: () => {
					toast.success(withCode`Deleted ${ws.name}`);
					setDeleteOpen(false);
					void callUnaryMethod(transport, listOrgWorkspaces, { orgId, pageSize: 2 })
						.then(
							(res) => res.workspaces.find((w) => w.id !== ws.id),
							() => undefined,
						)
						.then(async (next) => {
							void queryClient.invalidateQueries();
							await navigate(next ? workspacePath(orgId, next.id) : "/organizations");
						});
				},
				onError: (err) => {
					toastConnectError(err, "Failed to delete workspace");
				},
			},
		);
	};

	return (
		<div className="flex flex-col gap-[22px]">
			<SettingsSection title="General">
				<SettingsCard className="flex flex-col gap-4 px-5 py-[18px]">
					<Field label="Name" error={shownErr}>
						<Input
							value={current.name}
							placeholder="storefront"
							disabled={!canWrite}
							aria-invalid={shownErr !== null}
							className="h-9 font-mono text-[13.5px]"
							onChange={(e) => {
								edit({ name: e.target.value });
							}}
						/>
					</Field>
					<Field
						label="Description"
						hint={`${charCount(current.description).toString()} / ${MAX_DESCRIPTION.toString()}`}
					>
						<Textarea
							rows={2}
							value={current.description}
							placeholder="What runs in this workspace"
							disabled={!canWrite}
							className="text-[13.5px]"
							onChange={(e) => {
								edit({ description: clampChars(e.target.value, MAX_DESCRIPTION) });
							}}
						/>
					</Field>
					<KeyValues
						items={[
							[
								"ID",
								<CopyId
									key="id"
									title="Copy ID"
									toastText="Copied ID"
									value={ws.id}
									className="h-6 max-w-full bg-panel2 px-2 font-mono text-[12px] font-normal"
								>
									<span className="truncate">{ws.id}</span>
								</CopyId>,
							],
							[
								"Organization",
								<span key="org" className="font-mono">
									{ws.orgName}
								</span>,
							],
							["Created", created],
						]}
					/>
				</SettingsCard>
			</SettingsSection>

			<EnvironmentsSection
				orgId={ws.orgId}
				workspaceId={ws.id}
				workspaceName={ws.name}
				canWrite={canWrite}
				canAdmin={canAdmin}
			/>

			<RetentionSection workspace={ws} canWrite={canWrite} />

			<SettingsSection title="Danger zone">
				<DangerZone
					title={
						<>
							Delete <InlineCode>{ws.name}</InlineCode>
						</>
					}
					description={subtitle}
					warn={hasRes}
					actionLabel="Delete workspace"
					blockedReason={blockedReason}
					onAction={() => {
						setDeleteOpen(true);
					}}
				/>
			</SettingsSection>

			{dirty && canWrite && (
				<SaveBar
					onDiscard={() => {
						onDraft(null);
					}}
					onSave={save}
					saving={update.isPending}
					disabledReason={nameErr}
				/>
			)}

			<ConfirmDeleteDialog
				open={deleteOpen}
				onOpenChange={setDeleteOpen}
				title={
					<>
						Delete <InlineCode>{ws.name}</InlineCode>?
					</>
				}
				text={
					<>
						This permanently deletes <InlineCode>{ws.name}</InlineCode>, its environments and everyone&apos;s access to
						it.
					</>
				}
				target={ws.name}
				confirmLabel="Delete workspace"
				pending={remove.isPending}
				onConfirm={confirmDelete}
			/>
		</div>
	);
}

export function SettingsSkeleton() {
	return (
		<div className="flex max-w-[960px] flex-col gap-[22px]">
			<Skeleton className="h-[220px] w-full rounded-card" />
			<Skeleton className="h-[74px] w-full rounded-card" />
		</div>
	);
}
