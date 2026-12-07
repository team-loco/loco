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

const EXPIRED: SetupFailure = {
	message: "This connection link expired or was already used. Start the connection again.",
	retry: true,
};
const INCOMPLETE: SetupFailure = {
	message:
		"This page is the end of a GitHub connection, and the link is missing what it needs. Start again from the organization settings.",
	retry: true,
};
const REQUESTED: SetupFailure = {
	message: "The GitHub account's owner has to approve the request first. Connect again once they have.",
	retry: false,
};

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
	const installationId = step.kind === "complete" ? (step.installationId ?? pending?.installationId) : undefined;
	const stale = step.kind === "complete" && (pending?.state !== step.state || installationId === undefined);
	const failure =
		rejected ?? (step.kind === "requested" ? REQUESTED : step.kind === "invalid" ? INCOMPLETE : stale ? EXPIRED : null);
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

	const retry = () => {
		if (orgId === null) return;
		start.mutate(
			{ orgId },
			{
				onSuccess: (next) => {
					writePending(pendingFrom(next, orgId, returnTo));
					redirectTo(next.installUrl);
				},
				onError: (err) => {
					setRejected(setupFailure(err));
				},
			},
		);
	};

	// A connection started elsewhere, such as the CLI, is not bound to this tab; the user says which organization gets it.
	if (failure === null && step.kind === "authorize" && pending?.state !== step.state) {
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
										start.mutate(
											{ orgId },
											{
												onSuccess: (next) => {
													writePending(pendingFrom(next, orgId, returnTo, step.installationId));
													redirectTo(next.authorizeUrl);
												},
												onError: (err) => {
													setRejected(setupFailure(err));
												},
											},
										);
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
							<Button type="button" disabled={start.isPending} onClick={retry}>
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
