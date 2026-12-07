import { useMutation, useQuery } from "@connectrpc/connect-query";
import { deleteSource, getSource, setSource } from "@gen/loco/github/v1/github-GitHubService_connectquery";
import { useState } from "react";

import { Button } from "@/components/design/Button";
import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { Dialog, DialogBody, DialogClose, DialogContent, DialogFooter } from "@/components/design/Dialog";
import { InlineCode, withCode } from "@/components/design/InlineCode";
import { Notice } from "@/components/design/Notice";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { Spinner } from "@/components/design/Spinner";
import { StatusBadge } from "@/components/design/StatusBadge";
import { useInstallations } from "@/hooks/useGitHubConnect";
import { getErrorMessage } from "@/lib/error-handler";
import {
	EMPTY_SOURCE,
	builderLabel,
	firstSourceError,
	isRevisionConflict,
	shortSha,
	sourceDockerfile,
	sourceErrors,
	sourceFolder,
	sourceToForm,
	type SourceForm,
} from "@/lib/github-source";
import { toast } from "@/lib/toast";
import { KeyValues } from "@/pages/settings/parts";

import { buildStatusStyle } from "./builds";
import { SourceFields } from "./SourceFields";
import { SettingsBlock } from "./SettingsSections";
import type { RegionView } from "./model";
import { useResourceBuilds } from "./useBuilds";
import { useDeployLatest } from "./useDeployLatest";

const RECENT_BUILDS = 10;
const CONFLICT_TEXT =
	"This service's source changed after you opened it. Your edits are kept; save again to replace the current source.";

/** The repository a service builds from in one environment, with Deploy latest, Edit and Disconnect. */
export function SourceSection({
	variant,
	orgId,
	workspaceId,
	resourceId,
	environmentId,
	regions,
	canWrite,
}: {
	/** The overview shows a saved source only; settings also offers to connect one. */
	variant: "overview" | "settings";
	orgId: string;
	workspaceId: string;
	resourceId: string;
	environmentId: string;
	regions: RegionView[];
	canWrite: boolean;
}) {
	const saved = useQuery(getSource, { resourceId, environmentId }, { enabled: environmentId !== "" });
	const installations = useInstallations(orgId);
	const builds = useResourceBuilds(resourceId, environmentId, RECENT_BUILDS, []);
	const latest = useDeployLatest(workspaceId, resourceId, environmentId, regions);
	const remove = useMutation(deleteSource);
	const [editing, setEditing] = useState(false);
	const [disconnecting, setDisconnecting] = useState(false);
	const [disconnectError, setDisconnectError] = useState<string | null>(null);

	const source = saved.data?.source;
	const lastBuild = builds.builds.find((build) => build.sourceType === "github");
	const reload = async () => {
		await saved.refetch();
	};

	if (saved.isPending && variant === "settings") {
		return (
			<SettingsBlock id="set-source" title="Source">
				<Skeleton className="h-24 w-full" />
			</SettingsBlock>
		);
	}
	if (source === undefined && variant === "overview") return null;

	const body =
		saved.error !== null ? (
			<Notice tone="bad">{getErrorMessage(saved.error, "Couldn't load the source")}</Notice>
		) : source === undefined ? (
			<div className="flex flex-wrap items-center justify-between gap-3">
				<span className="text-[13px] text-fg3">No repository is connected in this environment.</span>
				{canWrite && (
					<Button
						type="button"
						variant="outline"
						size="sm"
						onClick={() => {
							setEditing(true);
						}}
					>
						Connect a repository
					</Button>
				)}
			</div>
		) : (
			<div className="flex flex-col gap-4">
				<KeyValues
					items={[
						["Repository", <InlineCode key="repo">{source.repository}</InlineCode>],
						["Branch", <InlineCode key="branch">{source.branch}</InlineCode>],
						["Folder", <InlineCode key="folder">{source.folder}</InlineCode>],
						["Builder", builderLabel(source.dockerfilePath)],
						[
							"Last build",
							lastBuild === undefined ? (
								"None yet"
							) : (
								<span key="build" className="flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1">
									<InlineCode>{shortSha(lastBuild.gitCommit ?? "")}</InlineCode>
									<StatusBadge {...buildStatusStyle(lastBuild.status)} />
									{lastBuild.gitCommitMessage !== undefined && (
										<span className="min-w-0 truncate text-fg3">{lastBuild.gitCommitMessage}</span>
									)}
								</span>
							),
						],
					]}
				/>
				{latest.failure !== null && (
					<Notice tone="bad" title="Deploy latest didn't finish">
						{latest.failure}
					</Notice>
				)}
				{disconnectError !== null && <Notice tone="bad">{disconnectError}</Notice>}
				{canWrite && (
					<div className="flex flex-wrap gap-2">
						<Button
							type="button"
							disabled={latest.pending}
							onClick={() => {
								void latest.deployLatest().then((deployed) => {
									if (deployed) toast.success("Building and deploying the latest commit");
								});
							}}
						>
							{latest.pending && <Spinner aria-hidden />}
							{latest.retrying ? "Retry deployment" : "Deploy latest"}
						</Button>
						<Button
							type="button"
							variant="outline"
							disabled={latest.pending}
							onClick={() => {
								setEditing(true);
							}}
						>
							Edit
						</Button>
						<Button
							type="button"
							variant="destructive-outline"
							disabled={latest.pending}
							onClick={() => {
								setDisconnectError(null);
								setDisconnecting(true);
							}}
						>
							Disconnect
						</Button>
					</div>
				)}
			</div>
		);

	return (
		<>
			{variant === "overview" ? (
				<Section title="Source" className="max-w-[960px]">
					<div className="px-5 py-[18px]">{body}</div>
				</Section>
			) : (
				<SettingsBlock id="set-source" title="Source" hint="Build this service from a repository on GitHub.">
					{body}
				</SettingsBlock>
			)}
			{editing && (
				<EditSourceDialog
					orgId={orgId}
					workspaceId={workspaceId}
					resourceId={resourceId}
					environmentId={environmentId}
					revision={saved.data?.revision ?? 0n}
					initial={source === undefined ? EMPTY_SOURCE : sourceToForm(source, installations.data?.installations ?? [])}
					connecting={source === undefined}
					onClose={() => {
						setEditing(false);
					}}
					onConflict={reload}
					onSaved={async () => {
						await reload();
						setEditing(false);
					}}
				/>
			)}
			<ConfirmDialog
				open={disconnecting}
				title="Disconnect the repository?"
				description={
					source === undefined
						? ""
						: withCode`Loco stops building ${source.repository} for this service in this environment. Running deployments and past builds stay.`
				}
				confirmLabel="Disconnect"
				pendingLabel="Disconnecting…"
				confirmVariant="destructive"
				pending={remove.isPending}
				onClose={() => {
					setDisconnecting(false);
				}}
				onConfirm={() => {
					remove.mutate(
						{ resourceId, environmentId, revision: saved.data?.revision ?? 0n },
						{
							onSuccess: () => {
								setDisconnecting(false);
								void reload();
							},
							onError: (err) => {
								setDisconnecting(false);
								setDisconnectError(
									isRevisionConflict(err)
										? "The source changed after you opened it. It is reloaded; try again."
										: getErrorMessage(err, "Couldn't disconnect the repository"),
								);
								void reload();
							},
						},
					);
				}}
			/>
		</>
	);
}

function EditSourceDialog({
	orgId,
	workspaceId,
	resourceId,
	environmentId,
	revision,
	initial,
	connecting,
	onClose,
	onConflict,
	onSaved,
}: {
	orgId: string;
	workspaceId: string;
	resourceId: string;
	environmentId: string;
	revision: bigint;
	initial: SourceForm;
	connecting: boolean;
	onClose: () => void;
	onConflict: () => Promise<void>;
	onSaved: () => Promise<void>;
}) {
	const [form, setForm] = useState<SourceForm>(initial);
	const [tried, setTried] = useState(false);
	const [message, setMessage] = useState<string | null>(null);
	const save = useMutation(setSource);
	const errors = sourceErrors(form);
	return (
		<Dialog
			open
			onOpenChange={(open) => {
				if (!open && !save.isPending) onClose();
			}}
		>
			<DialogContent
				title={connecting ? "Connect a repository" : "Edit the source"}
				size="form"
				showCloseButton={false}
			>
				<form
					noValidate
					className="contents"
					onSubmit={(e) => {
						e.preventDefault();
						setTried(true);
						if (firstSourceError(errors) !== null || save.isPending) return;
						setMessage(null);
						save.mutate(
							{
								resourceId,
								environmentId,
								revision,
								repository: form.repository.trim(),
								branch: form.branch.trim(),
								folder: sourceFolder(form),
								...(sourceDockerfile(form) === undefined ? {} : { dockerfilePath: sourceDockerfile(form) }),
							},
							{
								onSuccess: () => {
									void onSaved();
								},
								onError: (err) => {
									if (isRevisionConflict(err)) {
										setMessage(CONFLICT_TEXT);
										void onConflict();
									} else setMessage(getErrorMessage(err, "Couldn't save the source"));
								},
							},
						);
					}}
				>
					<DialogBody>
						<SourceFields
							orgId={orgId}
							workspaceId={workspaceId}
							value={form}
							errors={tried ? errors : undefined}
							disabled={save.isPending}
							onChange={(patch) => {
								setMessage(null);
								setForm({ ...form, ...patch });
							}}
						/>
						{message !== null && <Notice tone="bad">{message}</Notice>}
					</DialogBody>
					<DialogFooter>
						<DialogClose render={<Button type="button" variant="outline" disabled={save.isPending} />}>
							Cancel
						</DialogClose>
						<Button type="submit" disabled={save.isPending}>
							{save.isPending && <Spinner aria-hidden />}
							Save
						</Button>
					</DialogFooter>
				</form>
			</DialogContent>
		</Dialog>
	);
}
