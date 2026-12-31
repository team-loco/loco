import { onlineManager } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";

import { Notice } from "@/components/design/Notice";

const subscribe = (notify: () => void) => onlineManager.subscribe(notify);
const isOnline = () => onlineManager.isOnline();

/** Says so while the browser is offline; loads that wait for the connection resume when it returns. */
export function OfflineNotice() {
	const online = useSyncExternalStore(subscribe, isOnline);
	if (online) return null;
	return (
		<Notice tone="warn" role="status" title="You’re offline" className="mx-[clamp(16px,3vw,28px)] mt-4 w-auto">
			Pages that haven’t loaded yet will load when you’re back online.
		</Notice>
	);
}
