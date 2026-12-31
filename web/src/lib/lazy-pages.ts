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

// Which page's code an address needs, first match wins.
const PAGE_ROUTES: readonly (readonly [pattern: string, page: PageName])[] = [
	["/dashboard", "DashboardRedirect"],
	["/organizations", "Organizations"],
	["/github/setup", "GitHubSetup"],
	["/profile", "Settings"],
	["/tokens", "Tokens"],
	["/team", "Team"],
	["/org/:orgId/team", "Team"],
	["/org/:orgId/audit", "Audit"],
	["/org/:orgId/settings", "Settings"],
	["/system/audit", "Audit"],
	["/system/*", "System"],
	[WORKSPACE, "Dashboard"],
	[`${WORKSPACE}/deployments`, "Deployments"],
	[`${WORKSPACE}/map`, "ServiceMap"],
	[`${WORKSPACE}/resources`, "Resources"],
	[`${WORKSPACE}/resource/:resourceId`, "Resource"],
	[`${WORKSPACE}/secrets`, "Secrets"],
	[`${WORKSPACE}/previews`, "Previews"],
	[`${WORKSPACE}/webhooks`, "Webhooks"],
	[`${WORKSPACE}/observability`, "Observability"],
	[`${WORKSPACE}/settings`, "Settings"],
];

/** Starts downloading the code of the page an address opens; a failed download is retried when the page renders. */
export function preloadPage(pathname: string): void {
	const page = PAGE_ROUTES.find(([pattern]) => matchPath(pattern, pathname) !== null)?.[1];
	if (page !== undefined) pageImporters[page]().catch(() => undefined);
}
