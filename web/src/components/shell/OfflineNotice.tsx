import { onlineManager } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";

import { Notice } from "@/components/design/Notice";

const subscribe = (notify: () => void) => onlineManager.subscribe(notify);

/** Whether the browser is offline. */
export function useOffline(): boolean {
	return !useSyncExternalStore(subscribe, () => onlineManager.isOnline());
}

export function OfflineNotice() {
	if (!useOffline()) return null;
	return (
		<Notice tone="warn" role="status" title="You’re offline" className="mx-[clamp(16px,3vw,28px)] mt-4 w-auto">
			New data loads again when you reconnect. Changes can’t be saved until then.
		</Notice>
	);
}
