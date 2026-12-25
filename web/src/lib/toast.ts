// eslint-disable-next-line no-restricted-imports -- the one wrapper around sonner's toast
import { toast as sonner, type ExternalToast } from "sonner";

let shown = true;

/** Applies the signed-in person's toasts setting to every notification type, and returns the one it had. */
export function showToasts(show: boolean): boolean {
	const before = shown;
	shown = show;
	return before;
}

type Show = (message: Parameters<typeof sonner.success>[0], data?: ExternalToast) => string | number;

function quiet(show: Show): Show {
	return (message, data) => (shown ? show(message, data) : "");
}

export const toast = Object.assign(quiet(sonner), {
	dismiss: sonner.dismiss,
	success: quiet(sonner.success),
	info: quiet(sonner.info),
	warning: quiet(sonner.warning),
	error: quiet(sonner.error),
});
