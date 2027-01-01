import { create, toJsonString, type MessageInitShape } from "@bufbuild/protobuf";
import { useMutation } from "@connectrpc/connect-query";
import { useRef } from "react";
import { CreateDeploymentRequestSchema } from "@gen/loco/deployment/v1/deployment_pb";
import { createDeployment } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";

/** Creates a deployment; the same request sent again after a failure carries the same key, so it deploys once. */
export function useKeyedDeployment() {
	const { mutateAsync } = useMutation(createDeployment);
	const keysRef = useRef(new Map<string, string>());
	return async (init: MessageInitShape<typeof CreateDeploymentRequestSchema>) => {
		const request = create(CreateDeploymentRequestSchema, init);
		const content = toJsonString(CreateDeploymentRequestSchema, request);
		const idempotencyKey = keysRef.current.get(content) ?? crypto.randomUUID();
		keysRef.current.set(content, idempotencyKey);
		await mutateAsync({ ...request, idempotencyKey });
		keysRef.current.delete(content);
	};
}
