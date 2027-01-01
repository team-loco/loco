import { useMutation } from "@connectrpc/connect-query";
import { resolveRepository } from "@gen/loco/github/v1/github-GitHubService_connectquery";
import { Scope } from "@gen/loco/token/v1/token_pb";
import { SettingsIcon } from "lucide-react";
import { useId } from "react";

import { useHeldRead } from "@/hooks/useHeldError";
import { PartialError } from "@/components/design/ErrorState";
import { Button } from "@/components/design/Button";
import { Field } from "@/components/design/Field";
import { InlineCode } from "@/components/design/InlineCode";
import { Input } from "@/components/design/Input";
import { Notice } from "@/components/design/Notice";
import { SearchSelect } from "@/components/design/SearchSelect";
import { Skeleton } from "@/components/design/Skeleton";
import { useConnectGitHub, useInstallations } from "@/hooks/useGitHubConnect";
import { useBranches, useRepositories } from "@/hooks/useGitHubLists";
import { useMyScopes } from "@/hooks/useMyScopes";
import { getErrorMessage } from "@/lib/error-handler";
import {
	isGitHubUnavailable,
	isInstallationRequired,
	MEMBERS_ONLY_TEXT,
	UNAVAILABLE_TEXT,
	type SourceErrors,
	type SourceForm,
} from "@/lib/github-source";

// OWNER/REPO or a pasted repository address.
const REPOSITORY_TEXT_RE = /^(https?:\/\/\S+|[\w.-]+\/[\w.-]+)$/;

/** Where a service's code comes from: a repository, branch and folder, and optionally a Dockerfile. Shared by new and existing services and jobs. */
export function SourceFields({
	orgId,
	workspaceId,
	value,
	errors,
	disabled = false,
	onChange,
}: {
	orgId: string;
	workspaceId: string;
	value: SourceForm;
	/** The problems to show; omitted until the user has tried to save. */
	errors?: SourceErrors | undefined;
	disabled?: boolean;
	onChange: (patch: Partial<SourceForm>) => void;
}) {
	const installations = useInstallations(orgId);
	const connect = useConnectGitHub(orgId);
	const scopes = useMyScopes();
	const canConnect = scopes.holds(orgId, "", Scope.WRITE);
	const resolve = useMutation(resolveRepository);
	const hintId = useId();
	const list = installations.data?.installations ?? [];
	// With one connected account there is nothing to choose.
	const onlyAccount = list.length === 1 ? list[0] : undefined;
	const account = value.installationId === "" ? (onlyAccount?.id.toString() ?? "") : value.installationId;
	const installError = useHeldRead(installations);
	const repositories = useRepositories(workspaceId, account);
	const branches = useBranches(workspaceId, value.repository);

	if (scopes.isLoading) return <Skeleton className="h-24 w-full" />;
	if (!scopes.orgMember(orgId)) return <Notice>{MEMBERS_ONLY_TEXT}</Notice>;
	if (installError !== null) {
		return isGitHubUnavailable(installError) ? (
			<Notice tone="bad">{UNAVAILABLE_TEXT}</Notice>
		) : (
			<PartialError
				title="Couldn’t load the connected GitHub accounts"
				error={installError}
				onRetry={installations.refetch}
			/>
		);
	}
	if (installations.data === undefined) return <Skeleton className="h-24 w-full" />;
	if (!installations.data.configured) return <Notice>{UNAVAILABLE_TEXT}</Notice>;
	if (list.length === 0) {
		return (
			<Notice
				action={
					connect.unavailable || !canConnect ? undefined : (
						<Button type="button" size="sm" disabled={connect.isPending || disabled} onClick={connect.connect}>
							Connect GitHub
						</Button>
					)
				}
			>
				{connect.unavailable
					? UNAVAILABLE_TEXT
					: connect.error === null
						? canConnect
							? "Connect a GitHub account to build from its repositories."
							: "No GitHub account is connected. Ask an organization admin to connect one."
						: getErrorMessage(connect.error, "Couldn't start the connection")}
			</Notice>
		);
	}
	const repositoryOptions = repositories.items.map((r) => ({
		value: r.fullName,
		label: r.fullName,
		detail: r.private ? "private" : "public",
	}));
	const shownErrors = errors ?? { repository: null, branch: null, folder: null, dockerfilePath: null };
	const loadError = repositories.error ?? branches.error;
	return (
		<div className="flex flex-col gap-4">
			{loadError !== null &&
				(isGitHubUnavailable(loadError) ? (
					<Notice tone="bad">{UNAVAILABLE_TEXT}</Notice>
				) : (
					<PartialError
						title="Couldn’t load from GitHub"
						error={loadError}
						onRetry={async () =>
							await Promise.all(
								[repositories, branches]
									.filter((read) => read.error !== null)
									.map(async (read) => await read.refetch()),
							)
						}
					/>
				))}
			{connect.error !== null && !connect.unavailable && (
				<Notice tone="bad">{getErrorMessage(connect.error, "Couldn't open GitHub")}</Notice>
			)}
			<Field
				label="Account"
				aside={
					canConnect && !connect.unavailable ? (
						<Button
							type="button"
							variant="ghost"
							size="icon-xs"
							aria-label="Manage GitHub access"
							title="Add an account or change which repositories Loco can read"
							disabled={connect.isPending || disabled}
							onClick={connect.connect}
						>
							<SettingsIcon />
						</Button>
					) : undefined
				}
			>
				<SearchSelect
					options={list.map((i) => ({ value: i.id.toString(), label: i.accountLogin }))}
					value={account}
					placeholder="Choose an account"
					searchPlaceholder="Search accounts"
					disabled={disabled}
					mono
					onChange={(installationId) => {
						if (installationId === account) return;
						resolve.reset();
						onChange({ installationId, repository: "", branch: "" });
					}}
				/>
			</Field>
			{resolve.error !== null && (
				<Notice tone="bad">
					{isInstallationRequired(resolve.error)
						? "No connected GitHub account can read that repository."
						: getErrorMessage(resolve.error, "Couldn't find that repository")}
				</Notice>
			)}
			<Field
				label="Repository"
				error={shownErrors.repository}
				hint="Type OWNER/REPO to use a repository that is not listed."
			>
				<SearchSelect
					options={repositoryOptions}
					value={value.repository}
					placeholder={repositories.loading ? "Loading repositories…" : "Choose a repository"}
					searchPlaceholder="Search repositories"
					empty={
						repositories.loadingMore
							? "Loading more repositories…"
							: repositories.truncated
								? "The list is too long to load in full."
								: "No repository matches."
					}
					custom={{
						accepts: (text) => REPOSITORY_TEXT_RE.test(text),
						label: (text) => `Use ${text}`,
						onPick: (text) => {
							resolve.mutate(
								{ workspaceId, repository: text },
								{
									onSuccess: ({ repository }) => {
										if (repository === undefined) return;
										onChange({
											installationId: repository.installationId.toString(),
											repository: repository.fullName,
											branch: repository.defaultBranch,
										});
									},
								},
							);
						},
					}}
					disabled={disabled || account === ""}
					mono
					onChange={(repository) => {
						resolve.reset();
						const picked = repositories.items.find((r) => r.fullName === repository);
						onChange({ installationId: account, repository, branch: picked?.defaultBranch ?? "" });
					}}
				/>
			</Field>
			<Field label="Branch" error={shownErrors.branch}>
				<SearchSelect
					options={branches.items.map((b) => ({ value: b, label: b }))}
					value={value.branch}
					placeholder={value.repository === "" ? "Choose a repository first" : "Choose a branch"}
					searchPlaceholder="Search branches"
					empty={branches.loadingMore ? "Loading more branches…" : "No branch matches."}
					disabled={disabled || value.repository === ""}
					mono
					onChange={(branch) => {
						onChange({ branch });
					}}
				/>
			</Field>
			<div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
				<Field label="Folder" error={shownErrors.folder} hint="The build context inside the repository.">
					<Input
						value={value.folder}
						className="font-mono"
						placeholder="."
						autoComplete="off"
						spellCheck={false}
						disabled={disabled}
						aria-invalid={shownErrors.folder !== null}
						onChange={(e) => {
							onChange({ folder: e.target.value });
						}}
					/>
				</Field>
				<Field label="Dockerfile path" error={shownErrors.dockerfilePath} hint="Optional, relative to the folder.">
					<Input
						value={value.dockerfilePath}
						className="font-mono"
						placeholder="Dockerfile"
						autoComplete="off"
						spellCheck={false}
						disabled={disabled}
						aria-invalid={shownErrors.dockerfilePath !== null}
						aria-describedby={hintId}
						onChange={(e) => {
							onChange({ dockerfilePath: e.target.value });
						}}
					/>
				</Field>
			</div>
			<p id={hintId} className="m-0 text-[12.5px] text-fg3">
				Without a Dockerfile path, Loco uses a <InlineCode>Dockerfile</InlineCode> in the root of the folder if there is
				one, otherwise{" "}
				<a href="https://railpack.com" target="_blank" rel="noopener noreferrer" className="text-fg underline">
					Railpack
				</a>
				.
			</p>
		</div>
	);
}
