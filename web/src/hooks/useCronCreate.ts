import { createClient } from "@connectrpc/connect";
import { useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { ResourceService, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { resolveDraftImage } from "@/hooks/useImageCheck";
import { invalidateDeploys } from "@/hooks/workspaceDeployments";
import { getErrorMessage } from "@/lib/error-handler";
import type { CronSettings } from "@/lib/cron-form";
import { commandEntries, envVars, type EnvRow } from "@/lib/new-resource";

export interface CronCreateForm extends CronSettings {
	name: string;
	image: string;
	vars: EnvRow[];
}

/** The size and run limits both requests carry, from the typed fields. */
function cronRunFields(form: CronSettings) {
	const size = { cpu: form.cpu.trim(), memory: form.memory.trim() };
	return {
		schedule: form.schedule.trim(),
		timeZone: form.timeZone.trim(),
		timeoutSeconds: Number(form.timeoutSeconds),
		retries: Number(form.retries),
		size,
	};
}

/** Creates the cron job in the environment and deploys its first version; a failed deploy removes the job again. */
export function useCronCreate(workspaceId: string, env: Environment) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const [isPending, setIsPending] = useState(false);
	const [error, setError] = useState<string | null>(null);
	const [retainedResourceId, setRetainedResourceId] = useState<string>();

	const create = async (form: CronCreateForm): Promise<string | undefined> => {
		setError(null);
		setRetainedResourceId(undefined);
		setIsPending(true);
		let resourceId: string | undefined;
		try {
			const { image } = await resolveDraftImage(queryClient, transport, workspaceId, form.image);
			const { schedule, timeZone, timeoutSeconds, retries, size } = cronRunFields(form);
			const resources = createClient(ResourceService, transport);
			({ resourceId } = await resources.createResource({
				workspaceId,
				environmentId: env.id,
				name: form.name,
				type: ResourceType.CRON,
				spec: {
					spec: {
						case: "cron",
						value: {
							regions: Object.fromEntries(form.regions.map((r) => [r, { enabled: true, ...size }])),
							schedule,
							timeZone,
							timeoutSeconds,
							retries,
						},
					},
				},
			}));
			try {
				await createClient(DeploymentService, transport).createDeployment({
					resourceId,
					regions: form.regions,
					environmentId: env.id,
					spec: {
						spec: {
							case: "cron",
							value: {
								build: { type: "image", image },
								regions: Object.fromEntries(form.regions.map((r) => [r, size])),
								env: Object.fromEntries(envVars(form.vars)),
								command: commandEntries(form.command),
								args: commandEntries(form.args),
								schedule,
								timeZone,
								timeoutSeconds,
								retries,
							},
						},
					},
				});
			} catch (err) {
				const removed = await resources.deleteResource({ resourceId }).then(
					() => true,
					() => false,
				);
				if (removed) resourceId = undefined;
				else setRetainedResourceId(resourceId);
				throw err;
			}
			return resourceId;
		} catch (err) {
			setError(getErrorMessage(err, "Couldn't create the cron job"));
			return undefined;
		} finally {
			setIsPending(false);
			void invalidateDeploys(queryClient, transport, workspaceId, resourceId);
		}
	};

	return {
		isPending,
		error,
		retainedResourceId,
		create,
		clearError: () => {
			setError(null);
		},
	};
}
