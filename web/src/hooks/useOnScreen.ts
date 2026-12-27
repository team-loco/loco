import { useState, useSyncExternalStore, type RefCallback } from "react";

function subscribe(onChange: () => void): () => void {
	document.addEventListener("visibilitychange", onChange);
	return () => {
		document.removeEventListener("visibilitychange", onChange);
	};
}

function tabVisible(): boolean {
	return document.visibilityState === "visible";
}

/** Whether the node given `ref` is in the viewport of a tab the person can see. */
export function useOnScreen(): { ref: RefCallback<Element>; onScreen: boolean } {
	const [intersecting, setIntersecting] = useState(false);
	const visible = useSyncExternalStore(subscribe, tabVisible);
	const [ref] = useState(() => (node: Element | null) => {
		if (node === null) return;
		const observer = new IntersectionObserver((entries) => {
			setIntersecting(entries.at(-1)?.isIntersecting === true);
		});
		observer.observe(node);
		return () => {
			observer.disconnect();
		};
	});
	return { ref, onScreen: intersecting && visible };
}
