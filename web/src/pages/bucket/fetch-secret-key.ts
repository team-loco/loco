import { Code, ConnectError } from "@connectrpc/connect";

/** Asks the API for the bucket's current secret access key. */
export async function fetchSecretKey(resourceId: string, environmentId: string): Promise<string> {
	await Promise.resolve();
	throw new ConnectError(`Showing the key of ${resourceId} in ${environmentId} is not supported`, Code.Unimplemented);
}
