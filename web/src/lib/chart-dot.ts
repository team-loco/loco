import { createElement } from "react";

/** The dot for a series with one sample, which a line cannot draw; any other series draws none. */
export function loneSampleDot(samples: number, color: string, opacity = 1) {
	if (samples !== 1) return false;
	return { r: 2.5, fill: color, stroke: color, strokeDasharray: "none", fillOpacity: opacity, strokeOpacity: opacity };
}

/** A dot on each sample with no sample beside it, which has no line to draw it. */
export function isolatedDots(values: readonly (number | null | undefined)[], color: string) {
	return function IsolatedDot({ cx, cy, index = 0 }: { cx?: number; cy?: number; index?: number }) {
		const alone = values[index] != null && values[index - 1] == null && values[index + 1] == null;
		return alone
			? createElement("circle", { "data-slot": "lone-reading", cx, cy, r: 2.5, fill: color })
			: createElement("g");
	};
}
