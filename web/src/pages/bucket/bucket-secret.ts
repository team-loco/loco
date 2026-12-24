import { useMutation } from "@connectrpc/connect-query";
import { revealBucketKeys } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { toastConnectError } from "@/lib/error-handler";

/** Shows or copies the secret key on demand; the page holds the key only while it is shown. */
export function useSecretKey(resourceId: string, environmentId: string, onCopy: (value: string) => void) {
	const reveal = useMutation(revealBucketKeys, {
		gcTime: 0,
		onError: (error) => {
			toastConnectError(error, "Couldn't show the secret key");
		},
	});
	const fetchCopy = useMutation(revealBucketKeys, {
		gcTime: 0,
		onError: (error) => {
			toastConnectError(error, "Couldn't copy the secret key");
		},
	});
	const value = reveal.data?.secretAccessKey;
	const toggle = () => {
		if (value === undefined) reveal.mutate({ resourceId, environmentId });
		else reveal.reset();
	};
	const copy = () => {
		if (value !== undefined) {
			onCopy(value);
			return;
		}
		fetchCopy.mutate(
			{ resourceId, environmentId },
			{
				onSuccess: ({ secretAccessKey }) => {
					onCopy(secretAccessKey);
					fetchCopy.reset();
				},
			},
		);
	};
	return { value, pending: reveal.isPending || fetchCopy.isPending, toggle, copy };
}
