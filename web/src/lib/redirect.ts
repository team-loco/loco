/** Leaves the dashboard for an address on another site; replace keeps this page out of the browser's history. */
export function redirectTo(url: string, { replace = false }: { replace?: boolean } = {}): void {
	if (replace) window.location.replace(url);
	else window.location.assign(url);
}
