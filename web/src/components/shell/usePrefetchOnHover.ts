import { useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";
import { matchPath } from "react-router";

const RESOURCE_PATH = "/org/:orgId/wks/:workspaceId/resource/:resourceId";
// A pointer resting this long on a link counts as aiming at it, not passing over it.
const INTENT_MS = 80;

/** Fetches a resource page's data when the pointer rests on, or focus lands on, a link to it. */
export function usePrefetchOnHover() {
	const queryClient = useQueryClient();
	const transport = useTransport();
	useEffect(() => {
		let timer: ReturnType<typeof setTimeout> | undefined;
		const aim = (event: Event) => {
			clearTimeout(timer);
			const link = event.target instanceof Element ? event.target.closest("a[href]") : null;
			if (!(link instanceof HTMLAnchorElement) || link.origin !== window.location.origin) return;
			const params = matchPath(RESOURCE_PATH, link.pathname)?.params;
			if (params?.workspaceId === undefined || params.resourceId === undefined) return;
			const target = {
				workspaceId: params.workspaceId,
				resourceId: params.resourceId,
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
