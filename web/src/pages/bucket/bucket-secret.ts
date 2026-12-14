import { useMutation } from "@connectrpc/connect-query";
import { revealBucketKeys } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { toastConnectError } from "@/lib/error-handler";

/** Shows the secret key on demand; the mutation keeps the key only while it is shown and drops it when hidden. */
export function useSecretKey(resourceId: string, environmentId: string) {
	const reveal = useMutation(revealBucketKeys, {
		gcTime: 0,
		onError: (error) => {
			toastConnectError(error, "Couldn't show the secret key");
		},
	});
	const value = reveal.data?.secretAccessKey;
	const toggle = () => {
		if (value === undefined) reveal.mutate({ resourceId, environmentId });
		else reveal.reset();
	};
	return { value, pending: reveal.isPending, toggle };
}
