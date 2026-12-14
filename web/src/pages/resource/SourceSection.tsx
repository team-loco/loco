import { useMutation, useQuery } from "@connectrpc/connect-query";
import { deleteSource, getSource, setSource } from "@gen/loco/github/v1/github-GitHubService_connectquery";
import { parseAsStringLiteral, useQueryState } from "nuqs";
import { useState, type ReactNode } from "react";

import { Button } from "@/components/design/Button";
import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { Dialog, DialogBody, DialogClose, DialogContent, DialogFooter } from "@/components/design/Dialog";
import { InlineCode, withCode } from "@/components/design/InlineCode";
import { Notice } from "@/components/design/Notice";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { Spinner } from "@/components/design/Spinner";
import { StatusBadge } from "@/components/design/StatusBadge";
import { Switch } from "@/components/design/Switch";
import type { Source } from "@gen/loco/github/v1/github_pb";
import { useInstallations } from "@/hooks/useGitHubConnect";
import { useSessionForm } from "@/hooks/useSessionForm";
import { getErrorMessage } from "@/lib/error-handler";
import {
	EMPTY_SOURCE,
	builderLabel,
	firstSourceError,
	isRevisionConflict,
	shortSha,
	sourceErrors,
	parseSourceForm,
	sourceFields,
	sourceToForm,
	UNAVAILABLE_TEXT,
	type SourceForm,
} from "@/lib/github-source";
import { toast } from "@/lib/toast";
import { KeyValues } from "@/pages/settings/parts";

import { buildStatusStyle, GITHUB_SOURCE } from "./builds";
import { SourceFields } from "./SourceFields";
import { SettingsBlock } from "./SettingsSections";
import type { RegionView } from "./model";
import { currentSources } from "./redeploy";
import { useResourceBuilds } from "./useBuilds";
import { useDeployLatest } from "./useDeployLatest";

const RECENT_BUILDS = 10;
const CONFLICT_TEXT =
	"This service's source changed after you opened it. Your edits are kept; save again to replace the current source.";
const RELOADED_TEXT = "The source changed after you opened it. It is reloaded; try again.";

function sourceFailure(err: unknown, fallback: string): string {
	return isRevisionConflict(err) ? RELOADED_TEXT : getErrorMessage(err, fallback);
}

interface SourceScope {
	orgId: string;
	workspaceId: string;
	resourceId: string;
	environmentId: string;
}

/** The repository a service builds from in one environment, with Deploy latest, Edit and Disconnect. */
export function SourceSection({
	variant,
	regions,
	canWrite,
	managed,
	...scope
}: SourceScope & {
	/** The overview shows a saved source only; settings also offers to connect one. */
	variant: "overview" | "settings";
	regions: RegionView[];
	canWrite: boolean;
	/** A `loco.yaml` owns the source: it is shown read-only and changes only through the file. */
	managed: boolean;
}) {
	const { resourceId, environmentId } = scope;
	const saved = useQuery(getSource, { resourceId, environmentId }, { enabled: environmentId !== "" });
	const source = saved.data?.source;
	const revision = saved.data?.revision ?? 0n;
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

	let body: ReactNode;
	if (saved.error !== null) {
		body = <Notice tone="bad">{getErrorMessage(saved.error, "Couldn't load the source")}</Notice>;
	} else if (source === undefined && managed) {
		body = <span className="text-[13px] text-fg3">No repository is connected in this environment.</span>;
	} else if (source === undefined) {
		body = <NoSource {...scope} canWrite={canWrite} revision={revision} onSaved={reload} />;
	} else {
		body = (
			<SavedSource
				{...scope}
				source={source}
				revision={revision}
				regions={regions}
				canWrite={canWrite}
				managed={managed}
				showManagedLine={managed && variant === "overview"}
				reload={reload}
			/>
		);
	}
	return variant === "overview" ? (
		<Section title="Source" className="max-w-[960px]">
			<div className="px-5 py-[18px]">{body}</div>
		</Section>
	) : (
		<SettingsBlock id="set-source" title="Source" hint="Build this service from a repository on GitHub.">
			{body}
		</SettingsBlock>
	);
}

const SOURCE_DIALOG = parseAsStringLiteral(["edit"]).withOptions({ history: "replace" });

/** Whether the source dialog is open; it lives in the address so a connection round-trip reopens it. */
function useSourceDialog(allowed: boolean): [boolean, (open: boolean) => void] {
	const [dialog, setDialog] = useQueryState("source", SOURCE_DIALOG);
	return [
		allowed && dialog === "edit",
		(open) => {
			void setDialog(open ? "edit" : null);
		},
	];
}

/** A service without a saved source, in settings: connect one unless the server cannot. */
function NoSource({
	canWrite,
	revision,
	onSaved,
	...scope
}: SourceScope & { canWrite: boolean; revision: bigint; onSaved: () => Promise<void> }) {
	const installations = useInstallations(scope.orgId);
	const unavailable = installations.data?.configured === false;
	const canConnect = canWrite && !unavailable;
	const [connecting, setConnecting] = useSourceDialog(canConnect);
	return (
		<div className="flex flex-wrap items-center justify-between gap-3">
			<span className="text-[13px] text-fg3">
				{unavailable ? UNAVAILABLE_TEXT : "No repository is connected in this environment."}
			</span>
			{canConnect && (
				<Button
					type="button"
					variant="outline"
					size="sm"
					onClick={() => {
						setConnecting(true);
					}}
				>
					Connect a repository
				</Button>
			)}
			{connecting && (
				<EditSourceDialog
					key={scope.environmentId}
					{...scope}
					revision={revision}
					initial={EMPTY_SOURCE}
					connecting
					onClose={() => {
						setConnecting(false);
					}}
					onConflict={onSaved}
					onSaved={async () => {
						// Closes before the reload swaps this section for SavedSource.
						setConnecting(false);
						await onSaved();
					}}
				/>
			)}
		</div>
	);
}

function ManagedSourceLine() {
	return (
		<span className="text-[13px] text-fg3">
			Set in <InlineCode>loco.yaml</InlineCode>. Change it in the file and run <InlineCode>loco infra apply</InlineCode>
			.
		</span>
	);
}

function SavedSource({
	source,
	revision,
	regions,
	canWrite,
	managed,
	showManagedLine,
	reload,
	...scope
}: SourceScope & {
	source: Source;
	revision: bigint;
	regions: RegionView[];
	canWrite: boolean;
	managed: boolean;
	/** Settings already opens with the managed notice; the overview has none. */
	showManagedLine: boolean;
	reload: () => Promise<void>;
}) {
	const { orgId, workspaceId, resourceId, environmentId } = scope;
	const installations = useInstallations(orgId);
	const builds = useResourceBuilds(resourceId, environmentId, RECENT_BUILDS, []);
	const latest = useDeployLatest(workspaceId, resourceId, environmentId, regions);
	const remove = useMutation(deleteSource);
	const locked = !canWrite || managed;
	const [editing, setEditing] = useSourceDialog(!locked);
	const [disconnecting, setDisconnecting] = useState(false);
	const [disconnectError, setDisconnectError] = useState<string | null>(null);
	const saveAutoDeploy = useMutation(setSource, { onSuccess: reload });
	const [autoDeployError, setAutoDeployError] = useState<string | null>(null);
	const lastBuild = builds.builds.find((build) => build.sourceType === GITHUB_SOURCE);
	// Deploy latest replaces what runs now, so it needs something running.
	const running = currentSources(regions).length > 0;
	const saving = saveAutoDeploy.isPending;
	const setAutoDeploy = (autoDeploy: boolean) => {
		setAutoDeployError(null);
		saveAutoDeploy.mutate(
			{ resourceId, environmentId, revision, ...sourceFields(sourceToForm(source, [])), autoDeploy },
			{
				onError: (err) => {
					setAutoDeployError(sourceFailure(err, "Couldn't save the auto-deploy setting"));
					if (isRevisionConflict(err)) void reload();
				},
			},
		);
	};
	return (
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
			<div className="flex items-center justify-between gap-4">
				<span className="flex flex-col gap-0.5">
					<span className="text-[13.5px] font-medium">Auto-deploy</span>
					<span className="text-[12.5px] text-fg3">
						{withCode`Deploy every push to ${source.branch} to this environment.`}
					</span>
				</span>
				<Switch
					checked={(saving ? saveAutoDeploy.variables.autoDeploy : undefined) ?? source.autoDeploy}
					disabled={locked || saving}
					aria-label="Auto-deploy"
					onCheckedChange={(checked: boolean) => {
						setAutoDeploy(checked);
					}}
				/>
			</div>
			{autoDeployError !== null && <Notice tone="bad">{autoDeployError}</Notice>}
			{latest.failure !== null && (
				<Notice tone="bad" title="Deploy latest didn't finish">
					{latest.failure}
				</Notice>
			)}
			{disconnectError !== null && <Notice tone="bad">{disconnectError}</Notice>}
			{showManagedLine && <ManagedSourceLine />}
			{canWrite && !running && (
				<span className="text-[12.5px] text-fg3">
					Deploy this service once to use Deploy latest. It replaces what runs now.
				</span>
			)}
			{canWrite && (
				<div className="flex flex-wrap gap-2">
					{running && (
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
					)}
					{!locked && (
						<Button
							type="button"
							variant="outline"
							disabled={latest.pending || saving}
							onClick={() => {
								setEditing(true);
							}}
						>
							Edit
						</Button>
					)}
					{!locked && (
						<Button
							type="button"
							variant="destructive-outline"
							disabled={latest.pending || saving}
							onClick={() => {
								setDisconnectError(null);
								setDisconnecting(true);
							}}
						>
							Disconnect
						</Button>
					)}
				</div>
			)}
			{editing && (
				<EditSourceDialog
					key={scope.environmentId}
					{...scope}
					revision={revision}
					initial={sourceToForm(source, installations.data?.installations ?? [])}
					connecting={false}
					onClose={() => {
						setEditing(false);
					}}
					onConflict={reload}
					onSaved={async () => {
						// A build kept for a retry belongs to the source as it was.
						latest.reset();
						setAutoDeployError(null);
						await reload();
						setEditing(false);
					}}
				/>
			)}
			<ConfirmDialog
				open={disconnecting}
				title="Disconnect the repository?"
				description={withCode`Loco stops building ${source.repository} for this service in this environment. Running deployments and past builds stay.`}
				confirmLabel="Disconnect"
				pendingLabel="Disconnecting…"
				confirmVariant="destructive"
				pending={remove.isPending}
				onClose={() => {
					setDisconnecting(false);
				}}
				onConfirm={() => {
					remove.mutate(
						{ resourceId, environmentId, revision },
						{
							onSuccess: () => {
								setDisconnecting(false);
								void reload();
							},
							onError: (err) => {
								setDisconnecting(false);
								setDisconnectError(sourceFailure(err, "Couldn't disconnect the repository"));
								void reload();
							},
						},
					);
				}}
			/>
		</div>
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
	const [stored, updateForm, clearForm] = useSessionForm(
		`loco:edit-source:${resourceId}:${environmentId}:${revision.toString()}`,
		parseSourceForm,
	);
	const form = stored ?? initial;
	const [tried, setTried] = useState(false);
	const [message, setMessage] = useState<string | null>(null);
	const save = useMutation(setSource);
	const errors = sourceErrors(form);
	return (
		<Dialog
			open
			onOpenChange={(open) => {
				if (open || save.isPending) return;
				clearForm();
				onClose();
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
							{ resourceId, environmentId, revision, ...sourceFields(form) },
							{
								onSuccess: () => {
									void onSaved().finally(clearForm);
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
								updateForm((current) => ({ ...(current ?? initial), ...patch }));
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
