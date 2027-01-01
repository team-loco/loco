import { useMutation, useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { createDeployment } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";

import { withCode } from "@/components/design/InlineCode";
import { invalidateDeploys } from "@/hooks/workspace-deployments";
import { getErrorMessage } from "@/lib/error-handler";
import { toast } from "@/lib/toast";

import { DeployButton } from "./DeployButton";

interface Scope {
	workspaceId: string;
	resourceId: string;
	environmentId: string;
}

/** Deploys the resource's stored image, variables, command and args where nothing runs. */
export function DeployStored({ canWrite, ...scope }: Scope & { canWrite: boolean; name: string }) {
	if (!canWrite) return null;
	return <DeployStoredButton {...scope} />;
}

function DeployStoredButton({ workspaceId, resourceId, environmentId, name }: Scope & { name: string }) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const deploy = useMutation(createDeployment);
	// One key for every attempt, so a retry or a second click returns the same deployment.
	const [key] = useState(() => crypto.randomUUID());
	return (
		<DeployButton
			label={deploy.isSuccess ? "Deploying" : "Deploy"}
			pending={deploy.isPending}
			disabled={deploy.isSuccess}
			failureTitle="Deploy didn't start"
			failure={deploy.error === null ? null : getErrorMessage(deploy.error, "Couldn't create the deployment")}
			onClick={() => {
				deploy.mutate(
					{ resourceId, environmentId, idempotencyKey: key },
					{
						onSuccess: () => {
							toast.success(withCode`Deploying ${name}`);
							void invalidateDeploys(queryClient, transport, workspaceId, resourceId);
						},
					},
				);
			}}
		/>
	);
}
