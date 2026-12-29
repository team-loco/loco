import { createConnectQueryKey, useMutation, useQuery } from "@connectrpc/connect-query";
import {
	disconnectInstallation,
	getSource,
	listInstallations,
	listInstallationSources,
} from "@gen/loco/github/v1/github-GitHubService_connectquery";
import type { Installation, ListInstallationSourcesResponse } from "@gen/loco/github/v1/github_pb";
import { useQueryClient } from "@tanstack/react-query";

import { retrying, useHeldError } from "@/hooks/useHeldError";
import { PartialError } from "@/components/design/ErrorState";
import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { FactChips } from "@/components/design/FactChips";
import { InlineCode } from "@/components/design/InlineCode";
import { Skeleton } from "@/components/design/Skeleton";
import { useHeldWhileClosed } from "@/hooks/useHeldWhileClosed";
import { toastConnectError } from "@/lib/error-handler";
import { formatCount } from "@/lib/format";
import { toast } from "@/lib/toast";
import { getErrorMessage } from "@/lib/error-handler";

/** Lists the services and jobs that build through a connected GitHub account, then disconnects it. */
export function DisconnectGitHubDialog({
	orgId,
	installation,
	onClose,
}: {
	orgId: string;
	/** The account to disconnect, or null while the dialog is closed. */
	installation: Installation | null;
	onClose: () => void;
}) {
	const queryClient = useQueryClient();
	const mutation = useMutation(disconnectInstallation);
	const open = installation !== null;
	const shown = useHeldWhileClosed(installation, open);
	const login = shown?.accountLogin ?? "";
	const affected = useQuery(
		listInstallationSources,
		{ orgId, installationId: shown?.id ?? 0n },
		{ enabled: open, staleTime: 0, gcTime: 0 },
	);
	const loadError = useHeldError(affected.error, retrying(affected));
	const confirm = async () => {
		if (shown === null) return;
		try {
			await mutation.mutateAsync({ orgId, installationId: shown.id });
			await Promise.all([
				queryClient.invalidateQueries({
					queryKey: createConnectQueryKey({ schema: listInstallations, cardinality: undefined }),
				}),
				queryClient.invalidateQueries({
					queryKey: createConnectQueryKey({ schema: getSource, cardinality: undefined }),
				}),
			]);
			toast.success(`Disconnected ${login}`);
			onClose();
		} catch (err) {
			toastConnectError(err, "Couldn't disconnect the GitHub account");
		}
	};
	return (
		<ConfirmDialog
			open={open}
			title={
				<>
					Disconnect <InlineCode>{login}</InlineCode>?
				</>
			}
			description="Pushes and pull requests stop deploying to this organization. What is running keeps running. Other organizations connected to this account and the app on GitHub don't change."
			confirmLabel="Disconnect"
			pendingLabel="Disconnecting…"
			pending={mutation.isPending}
			confirmDisabled={affected.data === undefined}
			onConfirm={() => void confirm()}
			onClose={onClose}
		>
			{affected.data !== undefined ? (
				<AffectedSources affected={affected.data} />
			) : loadError !== null ? (
				<PartialError
					title="Couldn’t load the services and jobs that use it"
					detail={getErrorMessage(loadError)}
					error={loadError}
					onRetry={affected.refetch}
				/>
			) : (
				<Skeleton className="h-9 w-full" />
			)}
		</ConfirmDialog>
	);
}

function savedRepositories(n: number): string {
	return `${formatCount(n)} saved ${n === 1 ? "repository" : "repositories"}`;
}

/** Counts saved repositories: a service or job has one for each environment it builds in. */
function AffectedSources({ affected }: { affected: ListInstallationSourcesResponse }) {
	const { sources, totalCount } = affected;
	if (totalCount === 0)
		return <p className="m-0 text-[13px]">No service or job has a saved repository from this account.</p>;
	const unlisted = totalCount - sources.length;
	if (sources.length === 0) {
		return (
			<p className="m-0 text-[13px]">
				Services and jobs you don't have access to will lose {savedRepositories(totalCount)}.
			</p>
		);
	}
	return (
		<div className="flex w-full flex-col gap-2 text-[13px]">
			<p className="m-0">These services and jobs will lose their saved repository:</p>
			<ul
				aria-label="Services and jobs that lose their repository"
				className="m-0 max-h-60 list-none overflow-y-auto rounded-card border border-line px-3 py-0"
			>
				{sources.map((source) => (
					<li
						key={`${source.resourceId}/${source.environmentId}`}
						className="flex flex-col gap-1.5 border-b border-line py-2 last:border-b-0"
					>
						<span className="truncate font-medium">{source.resourceName}</span>
						<FactChips
							facts={[
								{ label: "Workspace", value: source.workspaceName },
								{ label: "Environment", value: source.environmentName },
							]}
						/>
					</li>
				))}
			</ul>
			{unlisted > 0 && (
				<p className="m-0 text-fg3">
					Not listed: {savedRepositories(unlisted)}, including any on services and jobs you don't have access to.
				</p>
			)}
		</div>
	);
}
