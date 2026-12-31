import { onlineManager } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";

import { Notice } from "@/components/design/Notice";

/** How long the browser stays offline before the notice shows, so a flapping connection does not shift the page. */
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

/** Says so while the browser is offline, above the loader and the shell alike. */
export function OfflineNotice() {
	const offline = useSyncExternalStore(subscribe, () => shown);
	if (!offline) return null;
	return (
		<Notice
			tone="warn"
			role="status"
			title="You’re offline"
			className="fixed bottom-4 left-1/2 z-50 w-[min(32rem,calc(100vw-2rem))] -translate-x-1/2 shadow-lg"
		>
			New data loads again when you reconnect. Changes can’t be saved until then.
		</Notice>
	);
}
