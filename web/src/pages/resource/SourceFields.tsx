import { useId } from "react";

import { Button } from "@/components/design/Button";
import { Field } from "@/components/design/Field";
import { InlineCode } from "@/components/design/InlineCode";
import { Input } from "@/components/design/Input";
import { Notice } from "@/components/design/Notice";
import { SearchSelect } from "@/components/design/SearchSelect";
import { Skeleton } from "@/components/design/Skeleton";
import { useConnectGitHub, useInstallations } from "@/hooks/useGitHubConnect";
import { useBranches, useRepositories } from "@/hooks/useGitHubLists";
import { getErrorMessage } from "@/lib/error-handler";
import { isGitHubUnavailable, UNAVAILABLE_TEXT, type SourceErrors, type SourceForm } from "@/lib/github-source";

/** Where a service's code comes from: a repository, branch and folder, and optionally a Dockerfile. Shared by new and existing services. */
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
	const hintId = useId();
	const list = installations.data?.installations ?? [];
	// With one connected account there is nothing to choose.
	const onlyAccount = list.length === 1 ? list[0] : undefined;
	const account = value.installationId === "" ? (onlyAccount?.id.toString() ?? "") : value.installationId;
	const repositories = useRepositories(workspaceId, account);
	const branches = useBranches(workspaceId, value.repository);

	if (installations.isPending) return <Skeleton className="h-24 w-full" />;
	if (installations.error !== null) {
		return (
			<Notice tone="bad">
				{isGitHubUnavailable(installations.error)
					? UNAVAILABLE_TEXT
					: getErrorMessage(installations.error, "Couldn't load the connected GitHub accounts")}
			</Notice>
		);
	}
	if (list.length === 0) {
		return (
			<Notice
				action={
					connect.unavailable ? undefined : (
						<Button type="button" size="sm" disabled={connect.isPending || disabled} onClick={connect.connect}>
							Connect GitHub
						</Button>
					)
				}
			>
				{connect.unavailable
					? UNAVAILABLE_TEXT
					: connect.error === null
						? "Connect a GitHub account to build from its repositories."
						: getErrorMessage(connect.error, "Couldn't start the connection")}
			</Notice>
		);
	}
	const repositoryOptions = repositories.repositories.map((r) => ({
		value: r.fullName,
		label: r.fullName,
		detail: r.private ? "private" : "public",
	}));
	const shownErrors = errors ?? { repository: null, branch: null, folder: null, dockerfilePath: null };
	const loadError = repositories.error ?? branches.error;
	return (
		<div className="flex flex-col gap-4">
			{loadError !== null && (
				<Notice tone="bad">
					{isGitHubUnavailable(loadError) ? UNAVAILABLE_TEXT : getErrorMessage(loadError, "Couldn't load from GitHub")}
				</Notice>
			)}
			<Field label="Account">
				<SearchSelect
					options={list.map((i) => ({ value: i.id.toString(), label: i.accountLogin }))}
					value={account}
					placeholder="Choose an account"
					searchPlaceholder="Search accounts"
					disabled={disabled}
					mono
					onChange={(installationId) => {
						if (installationId !== account) onChange({ installationId, repository: "", branch: "" });
					}}
				/>
			</Field>
			<Field label="Repository" error={shownErrors.repository}>
				<SearchSelect
					options={repositoryOptions}
					value={value.repository}
					placeholder={repositories.loading ? "Loading repositories…" : "Choose a repository"}
					searchPlaceholder="Search repositories"
					empty={repositories.loadingMore ? "Loading more repositories…" : "No repository matches."}
					disabled={disabled || account === ""}
					mono
					onChange={(repository) => {
						const picked = repositories.repositories.find((r) => r.fullName === repository);
						onChange({ installationId: account, repository, branch: picked?.defaultBranch ?? "" });
					}}
				/>
			</Field>
			<Field label="Branch" error={shownErrors.branch}>
				<SearchSelect
					options={branches.branches.map((b) => ({ value: b, label: b }))}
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
				Without a Dockerfile path, Loco uses a <InlineCode>Dockerfile</InlineCode> in the folder if there is one,
				otherwise Railpack.
			</p>
		</div>
	);
}
