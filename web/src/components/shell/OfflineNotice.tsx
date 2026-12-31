import { onlineManager } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";

import { Notice } from "@/components/design/Notice";

/** Milliseconds the browser stays offline before the notice shows. */
export const OFFLINE_NOTICE_DELAY_MS = 1000;

let shown = false;

function subscribe(notify: () => void) {
	let timer: ReturnType<typeof setTimeout> | undefined;
	const settle = (online: boolean) => {
		clearTimeout(timer);
		timer = undefined;
		if (online) {
			shown = false;
			notify();
			return;
		}
		timer = setTimeout(() => {
			shown = true;
			notify();
		}, OFFLINE_NOTICE_DELAY_MS);
	};
	settle(onlineManager.isOnline());
	const unsubscribe = onlineManager.subscribe(settle);
	return () => {
		unsubscribe();
		clearTimeout(timer);
		shown = false;
	};
}

/** Whether the browser has been offline for OFFLINE_NOTICE_DELAY_MS. */
export function useOffline(): boolean {
	return useSyncExternalStore(subscribe, () => shown);
}

/** The offline notice, in the page flow under the top bar. */
export function OfflineNotice() {
	if (!useOffline()) return null;
	return (
		<Notice tone="warn" role="status" title="You’re offline" className="mx-[clamp(16px,3vw,28px)] mt-4 w-auto">
			New data loads again when you reconnect. Changes can’t be saved until then.
		</Notice>
	);
}
