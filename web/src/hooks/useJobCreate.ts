import { createClient } from "@connectrpc/connect";
import { useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { ResourceService, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { resolveDraftImage } from "@/hooks/useImageCheck";
import { invalidateDeploys } from "@/hooks/workspace-deployments";
import { getErrorMessage } from "@/lib/error-handler";
import { settleFailedDeploy, type FailedDeploy } from "@/lib/first-deploy";
import { jobDeploymentSpec, regionSizes, type JobCreateForm } from "@/lib/job-form";
import { envVars } from "@/lib/new-resource";

/**
 * Creates the job in the environment and deploys its first version. An error the API sent back for the deploy
 * removes the job; a deploy with no answer keeps it.
 */
export function useJobCreate(workspaceId: string, env: Environment) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const [isPending, setIsPending] = useState(false);
	const [error, setError] = useState<string | null>(null);
	const [retainedResourceId, setRetainedResourceId] = useState<string>();
	const [failure, setFailure] = useState<Exclude<FailedDeploy, "removed">>();

	const create = async (form: JobCreateForm): Promise<string | undefined> => {
		if (retainedResourceId !== undefined) return undefined;
		setError(null);
		setFailure(undefined);
		setIsPending(true);
		let resourceId: string | undefined;
		try {
			const { image } = await resolveDraftImage(queryClient, transport, workspaceId, form.image);
			const sizes = regionSizes(form, {}, true);
			const resources = createClient(ResourceService, transport);
			({ resourceId } = await resources.createResource({
				workspaceId,
				environmentId: env.id,
				name: form.name,
				type: ResourceType.JOB,
				spec: {
					spec: {
						case: "job",
						value: {
							regions: Object.fromEntries(
								Object.entries(sizes).map(([region, size]) => [region, { enabled: true, ...size }]),
							),
							schedule: form.schedule.trim(),
							timeZone: form.timeZone.trim(),
							timeoutSeconds: Number(form.timeoutSeconds),
							retries: Number(form.retries),
						},
					},
				},
			}));
			const created = resourceId;
			try {
				await createClient(DeploymentService, transport).createDeployment({
					resourceId,
					regions: form.regions,
					environmentId: env.id,
					idempotencyKey: crypto.randomUUID(),
					spec: {
						spec: {
							case: "job",
							value: jobDeploymentSpec(form, { type: "image", image }, Object.fromEntries(envVars(form.vars)), sizes),
						},
					},
				});
			} catch (err) {
				const outcome = await settleFailedDeploy(
					err,
					async () => await resources.deleteResource({ resourceId: created }),
				);
				if (outcome === "removed") resourceId = undefined;
				else {
					setRetainedResourceId(resourceId);
					setFailure(outcome);
				}
				throw err;
			}
			return resourceId;
		} catch (err) {
			setError(getErrorMessage(err, "Couldn't create the job"));
			return undefined;
		} finally {
			setIsPending(false);
			void invalidateDeploys(queryClient, transport, workspaceId, resourceId);
		}
	};

	return {
		isPending,
		/** A create is running or its job is kept. */
		locked: isPending || retainedResourceId !== undefined,
		error,
		/** The job exists after a failed deploy; creating again would only find its name taken. */
		retainedResourceId,
		failure,
		create,
		clearError: () => {
			if (retainedResourceId === undefined) setError(null);
		},
	};
}
