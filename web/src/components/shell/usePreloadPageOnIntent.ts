import { useEffect } from "react";

import { preloadPage } from "@/lib/lazy-pages";

/** Downloads a page's code when the pointer reaches, or focus lands on, a link to it. */
export function usePreloadPageOnIntent() {
	useEffect(() => {
		const aim = (event: Event) => {
			const link = event.target instanceof Element ? event.target.closest("a[href]") : null;
			if (!(link instanceof HTMLAnchorElement) || link.origin !== window.location.origin) return;
			preloadPage(link.pathname);
		};
		document.addEventListener("pointerover", aim);
		document.addEventListener("focusin", aim);
		return () => {
			document.removeEventListener("pointerover", aim);
			document.removeEventListener("focusin", aim);
		};
	}, []);
}
