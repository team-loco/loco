import type { MessageInitShape } from "@bufbuild/protobuf";
import { createClient, type Transport } from "@connectrpc/connect";
import { useTransport } from "@connectrpc/connect-query";
import { useQueryClient, type QueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { DatabaseService, type DatabaseEngine } from "@gen/loco/database/v1/database_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { ResourceService, ResourceType, type ResourceSpecSchema } from "@gen/loco/resource/v1/resource_pb";
import { invalidateDeploys } from "@/hooks/workspace-deployments";
import { countCreatedResource } from "@/hooks/workspace-resources";
import { getErrorMessage } from "@/lib/error-handler";

export interface StorageCreateForm {
	name: string;
	description: string;
	spec:
		| Extract<NonNullable<MessageInitShape<typeof ResourceSpecSchema>["spec"]>, { case: "bucket" | "volume" }>
		| { case: "database"; value: { engine: DatabaseEngine; region: string; diskGib: number } };
}

const TYPES = { bucket: ResourceType.BUCKET, volume: ResourceType.VOLUME };

/** Creates a bucket, volume or database in the environment and returns the id of the resource to open. */
export async function createStorage(
	transport: Transport,
	queryClient: QueryClient,
	workspaceId: string,
	env: Environment,
	form: StorageCreateForm,
): Promise<string> {
	const name = form.name.trim();
	let resourceId: string;
	if (form.spec.case === "database") {
		const { serviceId } = await createClient(DatabaseService, transport).createDatabase({
			environmentId: env.id,
			name,
			...form.spec.value,
		});
		resourceId = serviceId;
		// The database's volume is a resource of its own.
		countCreatedResource(queryClient, transport, workspaceId);
	} else {
		const description = form.description.trim();
		({ resourceId } = await createClient(ResourceService, transport).createResource({
			workspaceId,
			environmentId: env.id,
			name,
			type: TYPES[form.spec.case],
			...(description === "" ? {} : { description }),
			spec: { spec: form.spec },
		}));
	}
	countCreatedResource(queryClient, transport, workspaceId);
	void invalidateDeploys(queryClient, transport, workspaceId, resourceId);
	return resourceId;
}

/**
 * Creates a bucket, volume or database in the environment; resolves to the id of the resource to open, or undefined
 * with `error` set.
 */
export function useStorageCreate(workspaceId: string, env: Environment) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const [isPending, setIsPending] = useState(false);
	const [error, setError] = useState<string | null>(null);

	const create = async (form: StorageCreateForm): Promise<string | undefined> => {
		setError(null);
		setIsPending(true);
		try {
			return await createStorage(transport, queryClient, workspaceId, env, form);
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
