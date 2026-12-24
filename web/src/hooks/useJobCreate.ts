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
import type { RetainedJob } from "@/lib/drafts";
import { settleFailedDeploy, unconfirmedDeployText } from "@/lib/first-deploy";
import { jobDeploymentSpec, regionSizes, type JobCreateForm } from "@/lib/job-form";
import { envVars } from "@/lib/new-resource";

const RETAINED_TEXT = {
	unconfirmed: unconfirmedDeployText("job"),
	left: "The job exists without a deployment.",
};

/** What a job that a deploy attempt left behind tells its draft. */
export function retainedJobText({ failure }: RetainedJob): string {
	return RETAINED_TEXT[failure];
}

/**
 * Creates the job in the environment and deploys its first version. An error the API sent back for the deploy
 * removes the job; a deploy with no answer keeps it. `onRetain` saves the job while its deploy is unfinished.
 */
export function useJobCreate(workspaceId: string, env: Environment, onRetain: (job: RetainedJob | undefined) => void) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const [isPending, setIsPending] = useState(false);
	const [error, setError] = useState<string | null>(null);

	const create = async (form: JobCreateForm): Promise<string | undefined> => {
		setError(null);
		setIsPending(true);
		let resourceId: string | undefined;
		try {
			const { image } = await resolveDraftImage(queryClient, transport, workspaceId, form.image);
			const sizes = regionSizes(form, {}, true);
			const resources = createClient(ResourceService, transport);
			const description = form.description.trim();
			({ resourceId } = await resources.createResource({
				workspaceId,
				environmentId: env.id,
				name: form.name,
				type: ResourceType.JOB,
				...(description === "" ? {} : { description }),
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
			onRetain({ resourceId: created, failure: "unconfirmed" });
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
				const message = getErrorMessage(err, "Couldn't start the deployment");
				if (outcome === "removed") {
					resourceId = undefined;
					onRetain(undefined);
					setError(`Couldn't deploy ${form.image.trim()}: ${message}`);
				} else {
					onRetain({ resourceId: created, failure: outcome });
					setError(`${message} ${RETAINED_TEXT[outcome]}`);
				}
				return undefined;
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
		error,
		create,
		clearError: () => {
			setError(null);
		},
	};
}
