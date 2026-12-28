import { writeStorage } from "@/lib/storage";

/** What a layout link's fragment starts with. A fragment reaches no server and no Referer header. */
export const LAYOUT_FRAGMENT = "#layout=";
/** The longest payload a layout link carries. */
export const MAX_LAYOUT_PAYLOAD = 32_768;
/** The session storage key of the layout link waiting for an answer. */
export const PENDING_LAYOUT_KEY = "loco.dashboard.shared-layout";

/**
 * Moves a layout link out of the address into the tab's session storage, where it waits for the dashboard. Call it
 * before the router reads the address: sign-in sends the address it returns to, fragment and all, to the API.
 */
export function keepSharedLayout(): void {
	const { hash, origin, pathname, search } = window.location;
	if (!hash.startsWith(LAYOUT_FRAGMENT)) return;
	// One character past the limit is enough to call a longer payload too large.
	const kept = hash.slice(0, LAYOUT_FRAGMENT.length + MAX_LAYOUT_PAYLOAD + 1);
	writeStorage(PENDING_LAYOUT_KEY, JSON.stringify(`${origin}/dashboard${kept}`), "session");
	window.history.replaceState(window.history.state, "", `${pathname}${search}`);
}
