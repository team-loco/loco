import { createQueryOptions, useTransport } from "@connectrpc/connect-query";
import { getDeployment } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { retrying, useHeldError } from "@/hooks/useHeldError";
import { Dialog, DialogContent, DialogTitle } from "@/components/design/Dialog";
import { ErrorState } from "@/components/design/ErrorState";
import { Skeleton } from "@/components/design/Skeleton";
import { SpecDialogContent } from "@/pages/resource/SpecDialog";

/** The spec of one deployment, in a dialog. */
export function DeploymentDetails({ id, onClose }: { id: string; onClose: () => void }) {
	const transport = useTransport();
	const query = useQuery(createQueryOptions(getDeployment, { deploymentId: id }, { transport }));
	const error = useHeldError(query.error, retrying(query));
	const deployment = query.data?.deployment;
	let content: ReactNode = (
		<DialogContent>
			<DialogTitle>Deployment</DialogTitle>
			<Skeleton className="h-32" />
		</DialogContent>
	);
	if (error !== null)
		content = (
			<DialogContent>
				<DialogTitle>Deployment</DialogTitle>
				<ErrorState error={error} what="deployment" rpc={getDeployment} onRetry={query.refetch} />
			</DialogContent>
		);
	if (deployment !== undefined)
		content = (
			<SpecDialogContent
				resourceName={deployment.resourceName}
				deployments={[deployment]}
				deploymentId={id}
				compareId={null}
				onChange={() => {}}
			/>
		);
	return (
		<Dialog
			open
			onOpenChange={(open) => {
				if (!open) onClose();
			}}
		>
			{content}
		</Dialog>
	);
}
