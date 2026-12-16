import { createClient } from "@connectrpc/connect";
import { useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { ResourceService, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { invalidateDeploys } from "@/hooks/workspace-deployments";
import { rulesToSpec, type RuleDraft } from "@/lib/bucket-expiry";
import { getErrorMessage } from "@/lib/error-handler";

export interface BucketCreateForm {
	name: string;
	description: string;
	region: string;
	rules: readonly RuleDraft[];
	/** The bucket's own size limit in bytes; without one, only its organization's limit holds it. */
	maxSizeBytes?: bigint;
}

/** Creates a bucket in the environment; resolves to its id, or undefined with `error` set. */
export function useBucketCreate(workspaceId: string, env: Environment) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const [isPending, setIsPending] = useState(false);
	const [error, setError] = useState<string | null>(null);

	const create = async (form: BucketCreateForm): Promise<string | undefined> => {
		setError(null);
		setIsPending(true);
		try {
			const description = form.description.trim();
			const { resourceId } = await createClient(ResourceService, transport).createResource({
				workspaceId,
				environmentId: env.id,
				name: form.name.trim(),
				type: ResourceType.BUCKET,
				...(description === "" ? {} : { description }),
				spec: {
					spec: {
						case: "bucket",
						value: { region: form.region, expiryRules: rulesToSpec(form.rules), maxSizeBytes: form.maxSizeBytes },
					},
				},
			});
			void invalidateDeploys(queryClient, transport, workspaceId, resourceId);
			return resourceId;
		} catch (err) {
			setError(getErrorMessage(err, "Couldn't create the bucket"));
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
