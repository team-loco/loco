import { useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";
import { matchPath } from "react-router";

import { preloadPage } from "@/lib/lazy-pages";
import { WORKSPACE_ROUTE } from "@/lib/routes";

// A pointer resting this long on a link counts as aiming at it, not passing over it.
const INTENT_MS = 80;

/** Downloads a page's code when the pointer reaches, or focus lands on, a link to it, and fetches a resource page's data once the pointer rests. */
export function usePrefetchOnHover() {
	const queryClient = useQueryClient();
	const transport = useTransport();
	useEffect(() => {
		let timer: ReturnType<typeof setTimeout> | undefined;
		const aim = (event: Event) => {
			clearTimeout(timer);
			const link = event.target instanceof Element ? event.target.closest("a[href]") : null;
			if (!(link instanceof HTMLAnchorElement) || link.origin !== window.location.origin) return;
			preloadPage(link.pathname);
			const workspace = matchPath(WORKSPACE_ROUTE, link.pathname)?.params;
			const resourceId = matchPath("/resource/:resourceId", `/${workspace?.["*"] ?? ""}`)?.params.resourceId;
			if (resourceId === undefined) return;
			const target = {
				resourceId,
				env: new URLSearchParams(link.search).get("env"),
			};
			timer = setTimeout(() => {
				// A failed prefetch leaves the page to load and report it.
				import("@/pages/resource/model")
					.then(async ({ prefetchResource }) => {
						await prefetchResource(queryClient, transport, target);
					})
					.catch(() => undefined);
			}, INTENT_MS);
		};
		document.addEventListener("pointerover", aim);
		document.addEventListener("focusin", aim);
		return () => {
			clearTimeout(timer);
			document.removeEventListener("pointerover", aim);
			document.removeEventListener("focusin", aim);
		};
	}, [queryClient, transport]);
}
