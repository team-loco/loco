import { useMutation, useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { createDeployment } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";

import { Button } from "@/components/design/Button";
import { Notice } from "@/components/design/Notice";
import { Spinner } from "@/components/design/Spinner";
import { invalidateDeploys } from "@/hooks/workspace-deployments";
import { getErrorMessage } from "@/lib/error-handler";
import { toast } from "@/lib/toast";

interface Scope {
	workspaceId: string;
	resourceId: string;
	environmentId: string;
}

/** Deploys the resource's stored image, variables, command and args where nothing runs. */
export function DeployStored({ canWrite, ...scope }: Scope & { canWrite: boolean }) {
	if (!canWrite) return null;
	return <DeployStoredButton {...scope} />;
}

function DeployStoredButton({ workspaceId, resourceId, environmentId }: Scope) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const deploy = useMutation(createDeployment);
	// One key per click, so a retried request creates one deployment.
	const [key, setKey] = useState(() => crypto.randomUUID());
	return (
		<>
			<Button
				type="button"
				size="sm"
				className="ml-auto"
				disabled={deploy.isPending}
				onClick={() => {
					deploy.mutate(
						{ resourceId, environmentId, idempotencyKey: key },
						{
							onSuccess: () => {
								setKey(crypto.randomUUID());
								toast.success("Deploying the saved settings");
								void invalidateDeploys(queryClient, transport, workspaceId, resourceId);
							},
						},
					);
				}}
			>
				{deploy.isPending && <Spinner aria-hidden />}
				Deploy
			</Button>
			{deploy.error !== null && (
				<Notice tone="bad" title="Deploy didn't start" className="basis-full">
					{getErrorMessage(deploy.error, "Couldn't create the deployment")}
				</Notice>
			)}
		</>
	);
}
