export type GatePhase = "waiting" | "denied" | "failed" | "ready";

/**
 * What a permission-gated page renders: its own page while access or data is still being read, a redirect when the
 * caller may not see it, the load error when the data failed, else the page with its data.
 */
export function gatePhase({
	waiting,
	permitted,
	loaded,
}: {
	waiting: boolean;
	permitted: boolean;
	loaded: boolean;
}): GatePhase {
	if (waiting) return "waiting";
	if (!permitted) return "denied";
	return loaded ? "ready" : "failed";
}

export type PageView = "loading" | "failed" | "empty" | "unmatched" | "list";

/** Which body a list page shows: the first matching state, in this order. */
export function pageView(state: { pending: boolean; failed: boolean; empty: boolean; unmatched: boolean }): PageView {
	if (state.pending) return "loading";
	if (state.failed) return "failed";
	if (state.empty) return "empty";
	return state.unmatched ? "unmatched" : "list";
}
