/** Leaves the dashboard for an address on another site. */
export function redirectTo(url: string): void {
	window.location.assign(url);
}
