import { useMutation, useQuery } from "@connectrpc/connect-query";
import { listInstallations, startInstallation } from "@gen/loco/github/v1/github-GitHubService_connectquery";

import { useMyScopes } from "@/hooks/useMyScopes";
import { isGitHubUnavailable } from "@/lib/github-source";
import { pendingFrom, writePending } from "@/lib/github-install";
import { redirectTo } from "@/lib/redirect";

/** The organization's connected GitHub accounts; only a member may list them, so others make no request. */
export function useInstallations(orgId: string) {
	const member = useMyScopes().orgMember(orgId);
	return useQuery(listInstallations, { orgId }, { enabled: orgId !== "" && member });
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
