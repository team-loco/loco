import { useMutation } from "@connectrpc/connect-query";
import {
	authorizeInstallation,
	completeInstallation,
	startInstallation,
} from "@gen/loco/github/v1/github-GitHubService_connectquery";
import { useEffect, useRef, useState } from "react";
import { useNavigate, useSearchParams } from "react-router";

import { Button } from "@/components/design/Button";
import { EmptyState } from "@/components/design/EmptyState";
import { InlineCode } from "@/components/design/InlineCode";
import { Page } from "@/components/design/Page";
import { Spinner } from "@/components/design/Spinner";
import { useOrgWorkspace } from "@/context/ContextProvider";
import {
	START_AGAIN_ELSEWHERE,
	afterAuthorize,
	clearPending,
	linkFailure,
	ownPending,
	pendingFrom,
	readPending,
	setupFailure,
	setupStep,
	writePending,
	type SetupFailure,
} from "@/lib/github-install";
import { redirectTo } from "@/lib/redirect";
import { orgSettingsPath } from "@/lib/routes";
import { toast } from "@/lib/toast";

import { GitHubAccounts } from "./GitHubAccounts";

/** Where GitHub sends the user after authorizing the app and after installing it; picks and connects the account. */
export function GitHubSetup() {
	const navigate = useNavigate();
	const [search] = useSearchParams();
	const { activeOrgId, activeWorkspaceId, orgs } = useOrgWorkspace();
	const [pending] = useState(readPending);
	const step = setupStep(search);
	const own = ownPending(step, pending);
	const [rejected, setRejected] = useState<SetupFailure | null>(null);
	const startedRef = useRef(false);
	const start = useMutation(startInstallation);
	const authorize = useMutation(authorizeInstallation);
	const complete = useMutation(completeInstallation);
	const authorized = authorize.data;
	const orgId = authorized?.orgId ?? own?.orgId ?? activeOrgId;
	const orgName = orgs.find((org) => org.id === orgId)?.name;
	const failure = rejected ?? linkFailure(step);
	// Only an organization this tab or the page has already named can be tried again.
	const asksOrg = step.kind === "installed" && own === null;
	const retryOrgId = authorized?.orgId ?? own?.orgId ?? (asksOrg ? activeOrgId : null);
	const choosing = authorized !== undefined && afterAuthorize(authorized.accounts, own).kind === "choose";
	const workspaceId = orgId === activeOrgId ? activeWorkspaceId : null;
	const returnTo = own?.returnTo ?? (orgId === null ? "/organizations" : orgSettingsPath(orgId, workspaceId));

	const reject = (err: unknown) => {
		setRejected(setupFailure(err));
	};
	const leave = () => {
		void navigate(returnTo, { replace: true });
	};
	const connect = (state: string, installationId: bigint) => {
		complete.mutate(
			{ state, installationId },
			{
				onSuccess: ({ installation }) => {
					clearPending();
					toast.success(`Connected ${installation?.accountLogin ?? "the GitHub account"}`);
					leave();
				},
				onError: reject,
			},
		);
	};

	// The page drives redirects through GitHub and API calls; each link is followed once. Its own
	// redirects replace the page, which keeps the browser's Back button from following the link again.
	useEffect(() => {
		if (startedRef.current || failure !== null) return;
		if (step.kind === "installed" && own !== null) {
			startedRef.current = true;
			writePending({ ...own, installationId: step.installationId });
			redirectTo(own.authorizeUrl, { replace: true });
			return;
		}
		if (step.kind !== "authorized") return;
		startedRef.current = true;
		authorize.mutate(
			{ state: step.state, code: step.code },
			{
				onSuccess: ({ accounts, installUrl }) => {
					const next = afterAuthorize(accounts, own);
					if (next.kind === "connect") connect(step.state, BigInt(next.installationId));
					if (next.kind === "install" && own !== null) {
						writePending({ ...own, installOpened: true });
						redirectTo(installUrl, { replace: true });
					}
				},
				onError: reject,
			},
		);
	});

	const startOver = (org: string, installationId?: string) => {
		start.mutate(
			{ orgId: org },
			{
				onSuccess: ({ authorizeUrl }) => {
					writePending(
						pendingFrom(authorizeUrl, org, returnTo, installationId === undefined ? {} : { installationId }),
					);
					redirectTo(authorizeUrl);
				},
				onError: reject,
			},
		);
	};

	if (failure !== null) {
		return (
			<Page>
				<EmptyState
					title="Couldn't connect GitHub"
					action={
						<>
							{failure.retry && retryOrgId !== null && (
								<Button
									type="button"
									disabled={start.isPending}
									onClick={() => {
										startOver(retryOrgId);
									}}
								>
									Try again
								</Button>
							)}
							<Button type="button" variant="outline" onClick={leave}>
								Back
							</Button>
						</>
					}
				>
					{failure.message}
					{failure.retry && retryOrgId === null && ` ${START_AGAIN_ELSEWHERE}`}
				</EmptyState>
			</Page>
		);
	}
	// An install that began outside this tab names no organization; the user says which one gets the account.
	if (asksOrg) {
		return (
			<Page>
				<EmptyState
					title={
						orgName === undefined ? (
							"Choose an organization first"
						) : (
							<>
								Connect this GitHub account to <InlineCode>{orgName}</InlineCode>?
							</>
						)
					}
					action={
						<>
							{orgId !== null && (
								<Button
									type="button"
									disabled={start.isPending}
									onClick={() => {
										startOver(orgId, step.installationId);
									}}
								>
									Connect
								</Button>
							)}
							<Button type="button" variant="outline" onClick={leave}>
								Cancel
							</Button>
						</>
					}
				>
					Switch to another organization first if this is not the one that should use it.
				</EmptyState>
			</Page>
		);
	}
	if (step.kind === "authorized" && choosing) {
		return (
			<GitHubAccounts
				authorized={authorized}
				orgName={orgName}
				connecting={complete.isPending}
				onConnect={(account) => {
					connect(step.state, account.installationId);
				}}
				onInstall={() => {
					const { authorizeUrl, installUrl } = authorized;
					writePending(pendingFrom(authorizeUrl, authorized.orgId, returnTo, { installOpened: true }));
					redirectTo(installUrl);
				}}
				onCancel={leave}
			/>
		);
	}
	return (
		<Page>
			<EmptyState icon={<Spinner aria-hidden />} title="Connecting your GitHub account">
				This takes a moment.
			</EmptyState>
		</Page>
	);
}
