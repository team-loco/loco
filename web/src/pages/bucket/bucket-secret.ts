import { useMutation } from "@connectrpc/connect-query";
import { revealBucketKeys } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { useState } from "react";

import { toastConnectError } from "@/lib/error-handler";

/** Shows the secret key on demand and forgets it as soon as it is hidden. */
export function useSecretKey(resourceId: string, environmentId: string) {
	const [shown, setShown] = useState(false);
	const reveal = useMutation(revealBucketKeys, {
		gcTime: 0,
		onSuccess: () => {
			setShown(true);
		},
		onError: (error) => {
			toastConnectError(error, "Couldn't show the secret key");
		},
	});
	const value = shown ? reveal.data?.secretAccessKey : undefined;
	const toggle = () => {
		if (shown) {
			setShown(false);
			reveal.reset();
		} else reveal.mutate({ resourceId, environmentId });
	};
	return { value, pending: reveal.isPending, toggle };
}
