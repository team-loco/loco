import { useEffect, type ReactNode } from "react";
import { useBlocker, type Location } from "react-router";

import { ConfirmDialog } from "@/components/design/ConfirmDialog";

function place(location: Location): string {
	return `${location.pathname}?env=${new URLSearchParams(location.search).get("env") ?? ""}`;
}

/** Asks before navigating away from, or reloading, a page with unsaved changes to `what`. */
export function LeaveGuard({ dirty, what }: { dirty: boolean; what: ReactNode }) {
	const blocker = useBlocker(
		({ currentLocation, nextLocation }) => dirty && place(currentLocation) !== place(nextLocation),
	);
	useEffect(() => {
		if (!dirty) return;
		const warn = (event: BeforeUnloadEvent) => {
			event.preventDefault();
		};
		window.addEventListener("beforeunload", warn);
		return () => {
			window.removeEventListener("beforeunload", warn);
		};
	}, [dirty]);
	return (
		<ConfirmDialog
			open={blocker.state === "blocked"}
			title="Discard unsaved changes?"
			description={<>The changes to {what} are not saved. Leaving this page discards them.</>}
			confirmLabel="Discard changes"
			cancelLabel="Keep editing"
			onConfirm={() => {
				blocker.proceed?.();
			}}
			onClose={() => {
				blocker.reset?.();
			}}
		/>
	);
}
