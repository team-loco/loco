import { useMutation, useQuery } from "@connectrpc/connect-query";
import { listInstallations, startInstallation } from "@gen/loco/github/v1/github-GitHubService_connectquery";

import { useMyScopes } from "@/hooks/useMyScopes";
import { isGitHubUnavailable, MEMBERS_ONLY_TEXT, UNAVAILABLE_TEXT } from "@/lib/github-source";
import { pendingFrom, writePending } from "@/lib/github-install";
import { redirectTo } from "@/lib/redirect";

/** The organization's connected GitHub accounts; only a member may list them, so others make no request. */
export function useInstallations(orgId: string) {
	const member = useMyScopes().orgMember(orgId);
	return useQuery(listInstallations, { orgId }, { enabled: orgId !== "" && member });
}

/** Why a caller outside the organization cannot build from its repositories, or null when they can or it isn't known yet. */
export function useMembersOnlyReason(orgId: string): string | null {
	const scopes = useMyScopes();
	if (scopes.isLoading) return null;
	return scopes.orgMember(orgId) ? null : MEMBERS_ONLY_TEXT;
}

/** Why the caller cannot start a service from a repository here, or null when they can or it isn't known yet. */
export function useRepositoryBlockedReason(orgId: string): string | null {
	const membersOnly = useMembersOnlyReason(orgId);
	const configured = useInstallations(orgId).data?.configured !== false;
	if (membersOnly !== null) return membersOnly;
	return configured ? null : UNAVAILABLE_TEXT;
}

/** Starts a connection and sends the user to GitHub's authorize page; they come back to this address. */
export function useConnectGitHub(orgId: string) {
	const start = useMutation(startInstallation);
	return {
		connect: () => {
			start.mutate(
				{ orgId },
				{
					onSuccess: (started) => {
						const returnTo = `${location.pathname}${location.search}${location.hash}`;
						writePending(pendingFrom(started.authorizeUrl, orgId, returnTo));
						redirectTo(started.authorizeUrl);
					},
				},
			);
		},
		isPending: start.isPending,
		error: start.error,
		unavailable: isGitHubUnavailable(start.error),
	};
}
