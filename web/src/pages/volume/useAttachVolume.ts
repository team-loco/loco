import type { MessageInitShape } from "@bufbuild/protobuf";
import { callUnaryMethod, useMutation, useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import type { VolumeMount } from "@gen/loco/deployment/v1/volume_pb";
import { getResource, updateResource } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { Resource, ResourceEnvironment, UpdateResourceRequestSchema } from "@gen/loco/resource/v1/resource_pb";

import { invalidateResourceSettings } from "@/hooks/workspace-resources";
import { getErrorMessage } from "@/lib/error-handler";
import { resourceConfiguration } from "@/lib/resource-regions";
import { fitsVolume } from "@/lib/volume";

export interface Attachment {
	mount: Pick<VolumeMount, "volumeId" | "path" | "user">;
	/** The volume's region, where the service or job must run. */
	region: string;
}

/** The regions, or job settings, that run the service or job once in `region`, keeping its size. */
function onePlacement(
	configuration: ResourceEnvironment,
	region: string,
	size: { cpu: string; memory: string },
): MessageInitShape<typeof UpdateResourceRequestSchema> {
	const spec = configuration.spec?.spec;
	if (spec?.case === "job") {
		const current = Object.values(spec.value.regions).find((target) => target.enabled);
		return {
			job: {
				schedule: spec.value.schedule,
				timeZone: spec.value.timeZone,
				paused: spec.value.paused,
				...(spec.value.timeoutSeconds === undefined ? {} : { timeoutSeconds: spec.value.timeoutSeconds }),
				...(spec.value.retries === undefined ? {} : { retries: spec.value.retries }),
				...(spec.value.observability === undefined ? {} : { observability: spec.value.observability }),
				regions: {
					[region]: {
						enabled: true,
						cpu: current?.cpu ?? size.cpu,
						memory: current?.memory ?? size.memory,
					},
				},
			},
		};
	}
	const targets = spec?.case === "service" ? Object.values(spec.value.regions) : [];
	const current = targets.find((target) => target.enabled);
	return {
		regions: {
			targets: {
				[region]: {
					enabled: true,
					cpu: current?.cpu ?? size.cpu,
					memory: current?.memory ?? size.memory,
					minReplicas: 1,
					maxReplicas: 1,
				},
			},
		},
		revision: configuration.revision,
	};
}

/**
 * Attaches a volume to a service or job, or detaches it with `null`, by saving its run settings. One that
 * doesn't run as a single replica in the volume's region is moved there first.
 */
export function useAttachVolume(
	resource: Resource,
	environmentId: string,
	defaultSize: { cpu: string; memory: string },
) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const { mutateAsync: update } = useMutation(updateResource);
	const [pending, setPending] = useState(false);
	const [error, setError] = useState<string | null>(null);

	/** Resolves to whether it saved. */
	const save = async (attachment: Attachment | null): Promise<boolean> => {
		setError(null);
		setPending(true);
		try {
			let configuration = resourceConfiguration(resource, environmentId);
			if (configuration === undefined) throw new Error(`${resource.name} is not in this environment yet.`);
			if (attachment !== null && !fitsVolume(configuration.spec, attachment.region)) {
				await update({
					resourceId: resource.id,
					environmentId,
					...onePlacement(configuration, attachment.region, defaultSize),
				});
				const latest = await callUnaryMethod(transport, getResource, {
					key: { case: "resourceId", value: resource.id },
				});
				configuration =
					latest.resource === undefined ? undefined : resourceConfiguration(latest.resource, environmentId);
				if (configuration === undefined) throw new Error(`${resource.name} is no longer in this environment.`);
			}
			await update({
				resourceId: resource.id,
				environmentId,
				runRevision: configuration.runRevision,
				run: {
					env: configuration.run?.env ?? {},
					command: configuration.run?.command ?? [],
					args: configuration.run?.args ?? [],
					...(attachment === null ? {} : { volume: attachment.mount }),
				},
			});
			return true;
		} catch (err) {
			setError(getErrorMessage(err, attachment === null ? "Couldn't detach the volume" : "Couldn't attach the volume"));
			return false;
		} finally {
			await invalidateResourceSettings(queryClient, transport, resource.workspaceId);
			setPending(false);
		}
	};

	return { save, pending, error };
}
