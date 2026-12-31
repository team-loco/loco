import type { QueryClient } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";
import { matchPath } from "react-router";

export const pageImporters = {
	Deployments: async () => await import("@/pages/Deployments"),
	Dashboard: async () => await import("@/pages/Dashboard"),
	ServiceMap: async () => await import("@/pages/ServiceMap"),
	Resources: async () => await import("@/pages/Resources"),
	Resource: async () => await import("@/pages/Resource"),
	Observability: async () => await import("@/pages/Observability"),
	Webhooks: async () => await import("@/pages/Webhooks"),
	Previews: async () => await import("@/pages/Previews"),
	Secrets: async () => await import("@/pages/Secrets"),
	Settings: async () => await import("@/pages/Settings"),
	Team: async () => await import("@/pages/Team"),
	Audit: async () => await import("@/pages/Audit"),
	Tokens: async () => await import("@/pages/Tokens"),
	System: async () => await import("@/pages/System"),
	Organizations: async () => await import("@/pages/Organizations"),
	GitHubSetup: async () => await import("@/pages/GitHubSetup"),
	DashboardRedirect: async () => await import("@/pages/DashboardRedirect"),
} as const;

type PageName = keyof typeof pageImporters;

const WORKSPACE = "/org/:orgId/wks/:workspaceId";

// The addresses each page renders; a page with no link to it lists none.
const PAGE_PATTERNS: Record<PageName, readonly string[]> = {
	Deployments: [`${WORKSPACE}/deployments`],
	Dashboard: [WORKSPACE],
	ServiceMap: [`${WORKSPACE}/map`],
	Resources: [`${WORKSPACE}/resources`],
	Resource: [`${WORKSPACE}/resource/:resourceId`],
	Observability: [`${WORKSPACE}/observability`],
	Webhooks: [`${WORKSPACE}/webhooks`],
	Previews: [`${WORKSPACE}/previews`],
	Secrets: [`${WORKSPACE}/secrets`],
	Settings: [`${WORKSPACE}/settings`, "/org/:orgId/settings", "/profile"],
	Team: ["/org/:orgId/team"],
	Audit: ["/org/:orgId/audit", "/system/audit"],
	Tokens: ["/tokens"],
	System: ["/system/*"],
	Organizations: ["/organizations"],
	GitHubSetup: [],
	DashboardRedirect: ["/dashboard"],
};

const PAGE_ROUTES = Object.entries(PAGE_PATTERNS).flatMap(([page, patterns]) =>
	patterns.map((pattern) => ({ page: page as PageName, pattern })),
);

/** The page whose code an address needs; of several matching patterns the longest, the most specific, wins. */
export function pageForAddress(address: string): PageName | null {
	const pathname = address.split(/[?#]/, 1)[0] ?? "";
	const matches = PAGE_ROUTES.filter(({ pattern }) => matchPath(pattern, pathname) !== null);
	matches.sort((a, b) => b.pattern.length - a.pattern.length);
	return matches[0]?.page ?? null;
}

/** Starts downloading the code of the page an address opens; a failed download is retried when the page renders. */
export function preloadPage(address: string): void {
	const page = pageForAddress(address);
	if (page !== null) pageImporters[page]().catch(() => undefined);
}

// A page whose code is still downloading this long after it was asked for shows a placeholder.
const SLOW_MS = 150;

let pendingLoads = 0;
let slow = false;
const watchers = new Set<() => void>();

function setSlow(next: boolean) {
	if (slow === next) return;
	slow = next;
	for (const watcher of watchers) watcher();
}

/** Downloads a page's code for rendering; `useSlowPageLoad` reports a download that outlasts `SLOW_MS`. */
export async function loadPage<K extends PageName>(name: K): Promise<Awaited<ReturnType<(typeof pageImporters)[K]>>> {
	pendingLoads += 1;
	const timer = setTimeout(() => {
		setSlow(pendingLoads > 0);
	}, SLOW_MS);
	try {
		return (await pageImporters[name]()) as Awaited<ReturnType<(typeof pageImporters)[K]>>;
	} finally {
		clearTimeout(timer);
		pendingLoads -= 1;
		if (pendingLoads === 0) setSlow(false);
	}
}

// The pages fetched first once the opened page has settled; the rest follow in the order of `pageImporters`.
const IDLE_PRIORITY: readonly PageName[] = [
	"Resources",
	"Observability",
	"Secrets",
	"Previews",
	"Webhooks",
	"Team",
	"Audit",
	"Tokens",
	"Settings",
	"Dashboard",
	"Deployments",
	"ServiceMap",
	"Resource",
];
const IDLE_PAGES: readonly PageName[] = [
	...IDLE_PRIORITY,
	...(Object.keys(pageImporters) as PageName[]).filter((page) => !IDLE_PRIORITY.includes(page)),
];
const IDLE_POLL_MS = 1000;
const IDLE_TIMEOUT_MS = 1000;

interface NetworkInformation {
	saveData?: boolean;
	effectiveType?: string;
}

function connection(): NetworkInformation | undefined {
	return (navigator as { connection?: NetworkInformation }).connection;
}

function savesData(): boolean {
	return connection()?.saveData === true;
}

function onSlowCellular(): boolean {
	const type = connection()?.effectiveType;
	return type === "2g" || type === "slow-2g";
}

async function afterIdle(): Promise<void> {
	await new Promise<void>((resolve) => {
		if ("requestIdleCallback" in window)
			window.requestIdleCallback(
				() => {
					resolve();
				},
				{ timeout: IDLE_TIMEOUT_MS },
			);
		else setTimeout(resolve, IDLE_TIMEOUT_MS);
	});
}

async function download(page: PageName): Promise<void> {
	await pageImporters[page]().catch(async () => await pageImporters[page]().catch(() => undefined));
}

/**
 * Downloads the code of every page, one at a time, once the opened page has settled: no page code and no data
 * request in flight, the tab visible and the browser idle. Does nothing on a data-saving or 2g connection.
 */
export async function preloadRemainingPages(signal: AbortSignal, queryClient: QueryClient): Promise<void> {
	if (savesData() || onSlowCellular()) return;
	const stopped = () => signal.aborted;
	const settled = () => pendingLoads === 0 && queryClient.isFetching() === 0 && document.visibilityState === "visible";
	const untilSettled = async () => {
		do await new Promise((resolve) => setTimeout(resolve, IDLE_POLL_MS));
		while (!stopped() && !settled());
	};
	await untilSettled();
	for (const page of IDLE_PAGES) {
		if (!settled()) await untilSettled();
		await afterIdle();
		if (stopped()) return;
		await download(page);
	}
}

/** Whether a page being opened has waited on its code for longer than a moment. */
export function useSlowPageLoad(): boolean {
	return useSyncExternalStore(
		(watcher) => {
			watchers.add(watcher);
			return () => {
				watchers.delete(watcher);
			};
		},
		() => slow,
	);
}
