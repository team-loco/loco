import { create } from "@bufbuild/protobuf";
import { useMutation, useQuery } from "@connectrpc/connect-query";
import { deleteUser, getAccountDeletionImpact } from "@gen/loco/user/v1/user-UserService_connectquery";
import type { User } from "@gen/loco/user/v1/user_pb";
import { TokenSchema, type Token } from "@gen/loco/token/v1/token_pb";
import { keepPreviousData, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { Link } from "react-router";
import { toast } from "@/lib/toast";

import { useAuth } from "@/auth/AuthProvider";
import { retrying, useHeldError } from "@/hooks/useHeldError";
import { PartialError } from "@/components/design/ErrorState";
import { Button } from "@/components/design/Button";
import { ConfirmDeleteDialog } from "@/components/design/ConfirmDeleteDialog";
import { DangerZone } from "@/components/design/DangerZone";
import { Pager } from "@/components/design/Pager";
import { Spinner } from "@/components/design/Spinner";
import { getErrorMessage } from "@/lib/error-handler";
import { RevokeDialog } from "@/pages/tokens/RevokeDialog";

import { SettingsCard } from "./parts";
import { withCode } from "@/components/design/InlineCode";

const SURVIVING_TOKENS =
	"Tokens issued (except personal tokens) keep working after you delete your account. Revoke unused tokens or arrange a handover with their administrators.";
const TOKEN_PAGE_SIZE = 10;

export function DeleteAccount({ user }: { user: User }) {
	const { logout, holdSignIn } = useAuth();
	const queryClient = useQueryClient();
	const [pages, setPages] = useState([""]);
	const impact = useQuery(
		getAccountDeletionImpact,
		{ pageSize: TOKEN_PAGE_SIZE, pageToken: pages.at(-1) ?? "" },
		{ placeholderData: keepPreviousData },
	);
	const impactError = useHeldError(impact.error, retrying(impact));
	const remove = useMutation(deleteUser);
	const [deleteOpen, setDeleteOpen] = useState(false);
	const [error, setError] = useState<string | null>(null);
	const [revoke, setRevoke] = useState<Token | null>(null);
	const [now] = useState(Date.now);
	const blockers = impact.data?.lastActiveAdminOrganizations ?? [];
	const blockedReason = impact.isPending
		? "Checking account deletion"
		: impact.isError
			? "Retry the account check before deleting"
			: null;

	const deletionBlocked = blockedReason !== null || blockers.length > 0;

	const refresh = () => {
		setPages([""]);
		void queryClient.invalidateQueries();
	};
	const confirmDelete = async () => {
		if (remove.isPending || deletionBlocked) return;
		setError(null);
		holdSignIn(true);
		try {
			await remove.mutateAsync({ userId: user.id });
		} catch (err) {
			holdSignIn(false);
			setError(getErrorMessage(err, "Failed to delete account"));
			setDeleteOpen(false);
			refresh();
			return;
		}
		toast.success("Account deleted");
		setDeleteOpen(false);
		await logout();
	};

	return (
		<>
			<DangerZone
				title="Delete your account"
				description="Deletes your profile, sessions and personal tokens, removes your memberships and signs you out. Your organizations, workspaces and their history stay."
				actionLabel="Delete account"
				blockedReason={blockedReason}
				onAction={() => {
					setError(null);
					setDeleteOpen(true);
				}}
			/>
			<SettingsCard className="flex flex-col gap-3 p-4">
				{error !== null && (
					<p role="alert" className="text-sm text-bad-fg">
						{error}
					</p>
				)}
				{impactError !== null ? (
					<PartialError
						title="Couldn’t check account deletion"
						detail={getErrorMessage(impactError)}
						error={impactError}
						onRetry={impact.refetch}
					/>
				) : impact.data === undefined ? (
					<p role="status" className="flex items-center gap-2 text-sm text-fg3">
						<Spinner className="size-4" />
						Checking account deletion…
					</p>
				) : (
					<>
						<p className="text-sm font-medium">Automation tokens</p>
						<p className="text-sm text-fg3">{SURVIVING_TOKENS}</p>
						{impact.data.hasInaccessibleOwnedTokens && (
							<p className="text-sm text-warn-fg">
								You also issued tokens for owners you can no longer access. Their administrators can review and revoke
								them.
							</p>
						)}
						{impact.data.ownedTokens.length === 0 ? (
							<p className="text-sm text-fg3">No active tokens to show on this page.</p>
						) : (
							<ul aria-label="Surviving automation tokens" className="list-none divide-y divide-line">
								{impact.data.ownedTokens.map((entry) => (
									<li
										key={`${entry.entityType}:${entry.entityId}:${entry.name}`}
										className="flex flex-wrap items-center justify-between gap-3 py-3"
									>
										<div className="min-w-0 flex-1 basis-40">
											<p className="break-all font-mono text-sm">{entry.name}</p>
											<p className="break-words text-xs text-fg3">{entry.ownerName}</p>
										</div>
										{entry.canRevoke ? (
											<Button
												variant="destructive-outline"
												size="sm"
												onClick={() => {
													setRevoke(
														create(TokenSchema, {
															name: entry.name,
															entityType: entry.entityType,
															entityId: entry.entityId,
															expiresAt: entry.expiresAt,
															displaySuffix: entry.displaySuffix,
														}),
													);
												}}
											>
												Revoke
											</Button>
										) : (
											<span className="text-xs text-fg3">Only an owner can revoke this</span>
										)}
									</li>
								))}
							</ul>
						)}
						<div className="flex flex-wrap items-center gap-2" aria-busy={impact.isFetching}>
							<Pager
								label={`Page ${pages.length.toString()}`}
								total={impact.data.ownedTokens.length}
								pageSizes={[TOKEN_PAGE_SIZE]}
								onPrev={
									pages.length === 1
										? null
										: () => {
												if (!impact.isFetching) setPages((current) => current.slice(0, -1));
											}
								}
								onNext={
									!impact.data.nextPageToken
										? null
										: () => {
												if (!impact.isFetching) setPages((current) => [...current, impact.data.nextPageToken]);
											}
								}
								className="flex-1 border-t-0 p-0"
							/>
							<Button variant="ghost" size="sm" disabled={impact.isFetching} onClick={refresh}>
								Check again
							</Button>
						</div>
					</>
				)}
			</SettingsCard>
			<ConfirmDeleteDialog
				open={deleteOpen}
				onOpenChange={setDeleteOpen}
				title="Delete your account"
				target={user.email}
				confirmLabel="Delete account"
				text="This permanently deletes your profile, sessions and personal tokens, removes your memberships and signs you out. Organizations, workspaces and their history stay."
				pending={remove.isPending}
				blocked={blockers.length > 0}
				onConfirm={() => void confirmDelete()}
			>
				{blockers.length > 0 && (
					<div className="flex flex-col gap-2">
						<p className="text-sm font-medium">These organizations need another active administrator</p>
						<p className="text-sm text-fg3">
							Assign another active member as an administrator on the Team page, then check again.
						</p>
						<ul aria-label="Organizations needing an administrator" className="list-none divide-y divide-line">
							{blockers.map((org) => (
								<li key={org.orgId} className="py-2">
									<Link
										className="text-sm text-foreground no-underline after:opacity-0 after:transition-opacity after:duration-120 after:content-['_→'/''] hover:after:opacity-100 motion-reduce:after:transition-none"
										to={`/org/${org.orgId}/team`}
									>
										{org.orgName}
									</Link>
								</li>
							))}
						</ul>
						{impact.data?.hasMoreBlockingOrganizations === true && (
							<p className="text-sm text-warn-fg">
								More organizations need another active administrator. Resolve these, then check again to review the
								rest.
							</p>
						)}
					</div>
				)}
				<p className="text-sm text-warn-fg">{SURVIVING_TOKENS}</p>
			</ConfirmDeleteDialog>
			<RevokeDialog
				token={revoke}
				now={now}
				onClose={() => {
					setRevoke(null);
				}}
				onRevoked={(name) => {
					setRevoke(null);
					toast.success(withCode`Revoked ${name}`);
					refresh();
				}}
			/>
		</>
	);
}
