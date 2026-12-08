import { useMutation } from "@connectrpc/connect-query";
import { completeInstallation, startInstallation } from "@gen/loco/github/v1/github-GitHubService_connectquery";
import { useEffect, useRef, useState } from "react";
import { useNavigate, useSearchParams } from "react-router";

import { Button } from "@/components/design/Button";
import { EmptyState } from "@/components/design/EmptyState";
import { InlineCode } from "@/components/design/InlineCode";
import { Page } from "@/components/design/Page";
import { Spinner } from "@/components/design/Spinner";
import { useOrgWorkspace } from "@/context/ContextProvider";
import {
	clearPending,
	completingInstallation,
	failureOf,
	pendingFrom,
	readPending,
	setupFailure,
	startedElsewhere,
	setupStep,
	writePending,
	type SetupFailure,
} from "@/lib/github-install";
import { redirectTo } from "@/lib/redirect";
import { orgSettingsPath } from "@/lib/routes";
import { toast } from "@/lib/toast";

/** Where GitHub sends the user after installing the app and after authorizing it; finishes the connection. */
export function GitHubSetup() {
	const navigate = useNavigate();
	const [search] = useSearchParams();
	const { activeOrgId, activeWorkspaceId, orgs } = useOrgWorkspace();
	const [pending] = useState(readPending);
	const step = setupStep(search);
	const [rejected, setRejected] = useState<SetupFailure | null>(null);
	const startedRef = useRef(false);
	const complete = useMutation(completeInstallation);
	const start = useMutation(startInstallation);
	const orgId = pending?.orgId ?? activeOrgId;
	const installationId = completingInstallation(step, pending);
	const failure = failureOf(step, pending, rejected);
	const returnTo = pending?.returnTo ?? (orgId === null ? "/organizations" : orgSettingsPath(orgId, activeWorkspaceId));

	// The page drives a redirect through GitHub and one API call; each step runs once.
	useEffect(() => {
		if (startedRef.current || failure !== null) return;
		if (step.kind === "authorize") {
			if (pending?.state !== step.state) return;
			startedRef.current = true;
			writePending({ ...pending, installationId: step.installationId });
			redirectTo(pending.authorizeUrl);
			return;
		}
		if (step.kind !== "complete" || installationId === undefined) return;
		startedRef.current = true;
		complete.mutate(
			{ state: step.state, installationId: BigInt(installationId), code: step.code },
			{
				onSuccess: ({ installation }) => {
					clearPending();
					toast.success(`Connected ${installation?.accountLogin ?? "the GitHub account"}`);
					void navigate(returnTo, { replace: true });
				},
				onError: (err) => {
					setRejected(setupFailure(err));
				},
			},
		);
	}, [step, pending, failure, installationId, orgId, returnTo, start, complete, navigate]);

	// A new connection goes to the install page, or straight to authorize for an installation the host already named.
	const startOver = (org: string, installed?: string) => {
		start.mutate(
			{ orgId: org },
			{
				onSuccess: (next) => {
					writePending(pendingFrom(next, org, returnTo, installed));
					redirectTo(installed === undefined ? next.installUrl : next.authorizeUrl);
				},
				onError: (err) => {
					setRejected(setupFailure(err));
				},
			},
		);
	};

	// A connection started elsewhere, such as the CLI, is not bound to this tab; the user says which organization gets it.
	if (failure === null && startedElsewhere(step, pending)) {
		const orgName = orgs.find((org) => org.id === activeOrgId)?.name;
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
							<Button
								type="button"
								variant="outline"
								onClick={() => {
									void navigate(returnTo, { replace: true });
								}}
							>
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
	if (failure === null) {
		return (
			<Page>
				<EmptyState icon={<Spinner aria-hidden />} title="Connecting your GitHub account">
					This takes a moment.
				</EmptyState>
			</Page>
		);
	}
	return (
		<Page>
			<EmptyState
				title="Couldn't connect GitHub"
				action={
					<>
						{failure.retry && orgId !== null && (
							<Button
								type="button"
								disabled={start.isPending}
								onClick={() => {
									startOver(orgId);
								}}
							>
								Try again
							</Button>
						)}
						<Button
							type="button"
							variant="outline"
							onClick={() => {
								void navigate(returnTo, { replace: true });
							}}
						>
							Back
						</Button>
					</>
				}
			>
				{failure.message}
			</EmptyState>
		</Page>
	);
}
