import type { FocusEvent } from "react";

/** Called with the box or line pointed at, or null once nothing is. */
export type OnPoint = (key: string | null) => void;

/** The events that tell a box or line is pointed at, or focused from the keyboard. */
export const pointing = (key: string, onPoint: OnPoint) => ({
	onPointerEnter: () => {
		onPoint(key);
	},
	onPointerLeave: () => {
		onPoint(null);
	},
	onFocus: (event: FocusEvent) => {
		if (event.currentTarget.matches(":focus-visible")) onPoint(key);
	},
	onBlur: () => {
		onPoint(null);
	},
});
