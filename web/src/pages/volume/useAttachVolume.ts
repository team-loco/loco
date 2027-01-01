import { create } from "@bufbuild/protobuf";
import { ConnectError } from "@connectrpc/connect";
import { useMutation, useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { BadRequestSchema } from "@gen/google/rpc/error_details_pb";
import type { VolumeMount } from "@gen/loco/deployment/v1/volume_pb";
import { updateResource } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { RegionTargetSchema, type Resource, type ResourceEnvironment } from "@gen/loco/resource/v1/resource_pb";

import { invalidateResourceSettings } from "@/hooks/workspace-resources";
import { getErrorMessage } from "@/lib/error-handler";
import { resourceConfiguration } from "@/lib/resource-regions";
import { fitsVolume } from "@/lib/volume";

export interface Attachment {
	mount: Pick<VolumeMount, "volumeId" | "path" | "user">;
	/** The volume's region, where the service or job must run. */
	region: string;
}

/**
 * The regions, or job settings, that run the service or job once in `region`, at the size it has there, else
 * the size another of its regions has, else `fallback`.
 */
function onePlacement(configuration: ResourceEnvironment, region: string, fallback: { cpu: string; memory: string }) {
	const spec = configuration.spec?.spec;
	const targets = spec?.case === "service" || spec?.case === "job" ? spec.value.regions : {};
	const current = targets[region] ?? Object.values(targets).find((target) => target.enabled);
	const size = { enabled: true, cpu: current?.cpu ?? fallback.cpu, memory: current?.memory ?? fallback.memory };
	const { revision } = configuration;
	if (spec?.case === "job")
		return { revision, job: { ...spec.value, regions: { [region]: create(RegionTargetSchema, size) } } };
	return { revision, regions: { targets: { [region]: { ...size, minReplicas: 1, maxReplicas: 1 } } } };
}

/** Why the API refused the folder, or undefined when it refused something else. */
function folderRefusal(error: unknown): string | undefined {
	if (!(error instanceof ConnectError)) return undefined;
	const violations = error.findDetails(BadRequestSchema).flatMap((detail) => detail.fieldViolations);
	return violations.find((violation) => violation.field === "volume.path")?.description;
}

/**
 * Attaches a volume to a service or job, or detaches it with `null`, by saving its run settings. One that
 * doesn't run as a single replica in the volume's region is moved there in the same request.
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
	const [refusedFolder, setRefusedFolder] = useState<{ path: string; message: string } | null>(null);

	/** Resolves to whether it saved. */
	const save = async (attachment: Attachment | null): Promise<boolean> => {
		setError(null);
		setRefusedFolder(null);
		setPending(true);
		try {
			const configuration = resourceConfiguration(resource, environmentId);
			if (configuration === undefined) throw new Error(`${resource.name} is not in this environment yet.`);
			const moves = attachment !== null && !fitsVolume(configuration.spec, attachment.region);
			await update({
				resourceId: resource.id,
				environmentId,
				...(moves ? onePlacement(configuration, attachment.region, defaultSize) : {}),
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
			const refusal = folderRefusal(err);
			if (attachment !== null && refusal !== undefined)
				setRefusedFolder({ path: attachment.mount.path, message: refusal });
			else
				setError(
					getErrorMessage(err, attachment === null ? "Couldn't detach the volume" : "Couldn't attach the volume"),
				);
			return false;
		} finally {
			await invalidateResourceSettings(queryClient, transport, resource.workspaceId);
			setPending(false);
		}
	};

	return { save, pending, error, refusedFolder };
}
