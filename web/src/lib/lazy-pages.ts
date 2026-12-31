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

// Pages fetched once the opened page has settled, the ones the sidebar links to first.
const IDLE_PAGES: readonly PageName[] = [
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
	"Organizations",
];
const IDLE_SETTLE_MS = 1000;
const IDLE_TIMEOUT_MS = 1000;

interface NetworkInformation {
	saveData?: boolean;
	effectiveType?: string;
}

function onSlowOrMeteredNetwork(): boolean {
	const connection = (navigator as { connection?: NetworkInformation }).connection;
	return connection?.saveData === true || connection?.effectiveType === "2g" || connection?.effectiveType === "slow-2g";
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

/** Downloads the code of the other pages one at a time, once the opened page's code has arrived and the browser is idle. Does nothing on a data-saving or 2g connection. */
export async function preloadRemainingPages(signal: AbortSignal): Promise<void> {
	if (onSlowOrMeteredNetwork()) return;
	const stopped = () => signal.aborted;
	for (;;) {
		await new Promise((resolve) => setTimeout(resolve, IDLE_SETTLE_MS));
		if (stopped()) return;
		if (pendingLoads === 0) break;
	}
	for (const page of IDLE_PAGES) {
		await afterIdle();
		if (stopped()) return;
		await pageImporters[page]().catch(() => undefined);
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
