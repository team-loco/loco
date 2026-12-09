import { useMutation } from "@tanstack/react-query";
import { useState } from "react";

import { toastConnectError } from "@/lib/error-handler";

import { fetchSecretKey } from "./fetch-secret-key";

/** Shows the secret key on demand and forgets it as soon as it is hidden. */
export function useSecretKey(resourceId: string, environmentId: string) {
	const [shown, setShown] = useState(false);
	const reveal = useMutation({
		mutationFn: async () => await fetchSecretKey(resourceId, environmentId),
		onSuccess: () => {
			setShown(true);
		},
		onError: (error) => {
			toastConnectError(error, "Couldn't show the secret key");
		},
	});
	const value = shown ? reveal.data : undefined;
	const toggle = () => {
		if (shown) {
			setShown(false);
			reveal.reset();
		} else reveal.mutate();
	};
	return { value, pending: reveal.isPending, toggle };
}
