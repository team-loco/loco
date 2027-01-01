import type { QueryClient } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";
import { matchPath, type DataRouter } from "react-router";

import { reload } from "./reload";
import { readStorage, removeStorage, writeStorage } from "./storage";
import { newerBuildServed } from "./update-check";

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

// A pointer or highlight resting on a link this long counts as aiming at it, not passing over it.
export const INTENT_MS = 80;
// A page whose code is still downloading this long after it was asked for shows a placeholder.
const SLOW_MS = 150;

const loaded = new Set<PageName>();

async function load<K extends PageName>(name: K): Promise<Awaited<ReturnType<(typeof pageImporters)[K]>>> {
	const module = (await pageImporters[name]()) as Awaited<ReturnType<(typeof pageImporters)[K]>>;
	loaded.add(name);
	return module;
}

interface NetworkInformation {
	saveData?: boolean;
	effectiveType?: string;
}

function dataIsScarce(): boolean {
	const connection = (navigator as { connection?: NetworkInformation }).connection;
	return connection?.saveData === true || connection?.effectiveType === "2g" || connection?.effectiveType === "slow-2g";
}

/** Starts downloading the code of the page an address opens; a failed download is retried when the page renders. */
export function preloadPage(address: string): void {
	const page = pageForAddress(address);
	if (page !== null && !dataIsScarce()) load(page).catch(() => undefined);
}

let intent: ReturnType<typeof setTimeout> | undefined;

/** Preloads the page for an address once the pointer or highlight has rested on it; a later call or `cancelPreload` withdraws it. */
export function preloadPageSoon(address: string): void {
	clearTimeout(intent);
	intent = setTimeout(() => {
		preloadPage(address);
	}, INTENT_MS);
}

export function cancelPreload(): void {
	clearTimeout(intent);
}

const pending = new Map<PageName, number>();
const slowPages = new Set<PageName>();
let currentPage: PageName | null = null;
const watchers = new Set<() => void>();

function notify() {
	for (const watcher of watchers) watcher();
}

/** Follows the router's address, which changes when a navigation starts, before the page it opens is shown. */
export function followRouter(router: Pick<DataRouter, "state" | "subscribe">): void {
	const follow = (pathname: string) => {
		currentPage = pageForAddress(pathname);
		notify();
	};
	follow(router.state.location.pathname);
	router.subscribe((state) => {
		follow(state.location.pathname);
	});
}

/** Downloads a page's code for rendering; the page counts as slow once the download outlasts `SLOW_MS`. */
export async function loadPage<K extends PageName>(name: K): Promise<Awaited<ReturnType<(typeof pageImporters)[K]>>> {
	pending.set(name, (pending.get(name) ?? 0) + 1);
	const timer = setTimeout(() => {
		slowPages.add(name);
		notify();
	}, SLOW_MS);
	try {
		return await load(name);
	} catch (error) {
		await reloadOnce();
		throw error;
	} finally {
		clearTimeout(timer);
		const left = (pending.get(name) ?? 1) - 1;
		if (left === 0) {
			pending.delete(name);
			slowPages.delete(name);
		} else pending.set(name, left);
		notify();
	}
}

/** Whether the code of the page the address opens has been downloading for longer than a moment. */
export function useSlowPageLoad(): boolean {
	return useSyncExternalStore(
		(watcher) => {
			watchers.add(watcher);
			return () => {
				watchers.delete(watcher);
			};
		},
		() => currentPage !== null && slowPages.has(currentPage),
	);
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
const IDLE_PAGES: readonly PageName[] = [...new Set([...IDLE_PRIORITY, ...(Object.keys(pageImporters) as PageName[])])];
const IDLE_POLL_MS = 1000;
const IDLE_TIMEOUT_MS = 1000;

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
	await load(page).catch(async () => await load(page).catch(() => undefined));
}

/** Downloads the pages not yet downloaded, one at a time, once nothing is loading and the browser is idle. */
export async function preloadRemainingPages(signal: AbortSignal, queryClient: QueryClient): Promise<void> {
	if (dataIsScarce()) return;
	const stopped = () => signal.aborted;
	const settled = () => pending.size === 0 && queryClient.isFetching() === 0 && document.visibilityState === "visible";
	const untilSettled = async () => {
		do await new Promise((resolve) => setTimeout(resolve, IDLE_POLL_MS));
		while (!stopped() && !settled());
	};
	await untilSettled();
	for (const page of IDLE_PAGES) {
		if (!settled()) await untilSettled();
		await afterIdle();
		if (stopped()) return;
		if (!loaded.has(page)) await download(page);
	}
}

// The session key of the last reload, the shortest time between two reloads, and how long a reload may take to start.
const RELOAD_KEY = "loco:page-code-reload:v1";
const RELOAD_GAP_MS = 60_000;
const RELOAD_START_MS = 3000;

let reloadAttempt: Promise<void> | undefined;

/** Reloads the app onto a newer build when one is served. Every failed download shares one attempt, which ends once the page is gone, or after `RELOAD_START_MS` when no reload happened. */
async function reloadOnce(): Promise<void> {
	reloadAttempt ??= reloadForNewBuild().finally(() => {
		reloadAttempt = undefined;
	});
	await reloadAttempt;
}

function reloadedRecently(): boolean {
	const age = Date.now() - Number(readStorage(RELOAD_KEY, "session"));
	return age >= 0 && age <= RELOAD_GAP_MS;
}

async function reloadForNewBuild(): Promise<void> {
	if (!(await newerBuildServed()) || reloadedRecently()) return;
	if (!writeStorage(RELOAD_KEY, String(Date.now()), "session")) return;
	reload();
	await new Promise((resolve) => setTimeout(resolve, RELOAD_START_MS));
	removeStorage(RELOAD_KEY, "session");
}
