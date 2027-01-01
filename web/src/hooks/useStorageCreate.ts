import type { MessageInitShape } from "@bufbuild/protobuf";
import { createClient } from "@connectrpc/connect";
import { useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { ResourceService, ResourceType, type ResourceSpecSchema } from "@gen/loco/resource/v1/resource_pb";
import { invalidateDeploys } from "@/hooks/workspace-deployments";
import { countCreatedResource } from "@/hooks/workspace-resources";
import { getErrorMessage } from "@/lib/error-handler";

export interface StorageCreateForm {
	name: string;
	description: string;
	spec: Extract<NonNullable<MessageInitShape<typeof ResourceSpecSchema>["spec"]>, { case: "bucket" | "volume" }>;
}

const TYPES = { bucket: ResourceType.BUCKET, volume: ResourceType.VOLUME };

/** Creates a bucket or volume in the environment; resolves to its id, or undefined with `error` set. */
export function useStorageCreate(workspaceId: string, env: Environment) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const [isPending, setIsPending] = useState(false);
	const [error, setError] = useState<string | null>(null);

	const create = async (form: StorageCreateForm): Promise<string | undefined> => {
		setError(null);
		setIsPending(true);
		try {
			const description = form.description.trim();
			const { resourceId } = await createClient(ResourceService, transport).createResource({
				workspaceId,
				environmentId: env.id,
				name: form.name.trim(),
				type: TYPES[form.spec.case],
				...(description === "" ? {} : { description }),
				spec: { spec: form.spec },
			});
			countCreatedResource(queryClient, transport, workspaceId);
			void invalidateDeploys(queryClient, transport, workspaceId, resourceId);
			return resourceId;
		} catch (err) {
			setError(getErrorMessage(err, `Couldn't create the ${form.spec.case}`));
			return undefined;
		} finally {
			setIsPending(false);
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
