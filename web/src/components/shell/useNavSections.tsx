import { Scope } from "@gen/loco/token/v1/token_pb";
import {
	BoxesIcon,
	Building2Icon,
	ChartLineIcon,
	GitPullRequestIcon,
	HardDriveIcon,
	HistoryIcon,
	KeyRoundIcon,
	LayoutGridIcon,
	ServerIcon,
	ShieldCheckIcon,
	LockKeyholeIcon,
	ScrollTextIcon,
	UsersIcon,
	WaypointsIcon,
	WebhookIcon,
} from "lucide-react";
import type { ReactNode } from "react";
import { createLoader, parseAsString, useQueryStates } from "nuqs";
import { useLocation } from "react-router";

import { useOrgWorkspace } from "@/context/ContextProvider";
import { useMyScopes } from "@/hooks/useMyScopes";
import { useAuditAccess } from "@/hooks/useAuditAccess";
import { WINDOW_PARSERS } from "@/lib/obs-time";
import { useInSystem } from "@/hooks/useInSystem";
import {
	atPath,
	CLUSTERS_PATH,
	OPERATORS_PATH,
	STORAGE_PATH,
	ORGS_PATH,
	SYSTEM_AUDIT_PATH,
	SYSTEM_WEBHOOKS_PATH,
	SYSTEM_PATH,
	USERS_PATH,
} from "@/lib/system";
import { carriedQuery, QUERY_PARSERS, queryStr, toQuery } from "@/pages/observability/query";
import {
	auditPath,
	previewsPath,
	secretsPath,
	webhooksPath,
	inResourcesSection,
	observabilityPath,
	observabilityViewParser,
	resourcesPath,
	SYSTEM_OBSERVABILITY_VIEWS,
	systemObservabilityPath,
	withEnv,
	workspacePath,
	type ObservabilityView,
} from "@/lib/routes";

export interface NavPage {
	name: string;
	icon: ReactNode;
	keywords: string;
	to: string | undefined;
	active: boolean;
}

export interface NavSection {
	label?: string;
	pages: NavPage[];
}

const OBSERVABILITY_PAGES: {
	view: ObservabilityView;
	name: string;
	icon: ReactNode;
}[] = [
	{ view: "logs", name: "Logs", icon: <ScrollTextIcon /> },
	{ view: "metrics", name: "Metrics", icon: <ChartLineIcon /> },
	{ view: "traces", name: "Traces", icon: <WaypointsIcon /> },
];

const NAV_PARAMS = { env: parseAsString, view: observabilityViewParser };
const loadCarried = createLoader({ ...WINDOW_PARSERS, ...QUERY_PARSERS });

/** The range and query of the page's URL, read as view reads them. */
function loadPage(search: string, view: ObservabilityView | undefined) {
	const { q, r, ...carried } = loadCarried(search);
	const { tokens, text } = toQuery({ q, r }, view);
	return { carried, query: queryStr(tokens, text) };
}

/** The System area's sections; the audit log is only for installation admins. */
function systemSections(pathname: string, search: string, installationAudit: boolean): NavSection[] {
	const current = SYSTEM_OBSERVABILITY_VIEWS.find((view) => atPath(pathname, `${SYSTEM_PATH}/${view}`));
	const { carried, query } = loadPage(search, current);
	return [
		{
			pages: [
				{
					name: "Overview",
					icon: <LayoutGridIcon />,
					keywords: "system fleet health",
					to: SYSTEM_PATH,
					active: atPath(pathname, SYSTEM_PATH, true),
				},
			],
		},
		{
			label: "Fleet",
			pages: [
				{
					name: "Clusters",
					icon: <ServerIcon />,
					keywords: "system workers regions agents",
					to: CLUSTERS_PATH,
					active: atPath(pathname, CLUSTERS_PATH),
				},
				{
					name: "Storage",
					icon: <HardDriveIcon />,
					keywords: "system volumes disks backups buckets object store problems",
					to: STORAGE_PATH,
					active: atPath(pathname, STORAGE_PATH),
				},
			],
		},
		{
			label: "Tenants",
			pages: [
				{
					name: "Organizations",
					icon: <Building2Icon />,
					keywords: "system tenants customers limits suspend",
					to: ORGS_PATH,
					active: atPath(pathname, ORGS_PATH),
				},
			],
		},
		{
			label: "People",
			pages: [
				{
					name: "Users",
					icon: <UsersIcon />,
					keywords: "system accounts suspend sign-in",
					to: USERS_PATH,
					active: atPath(pathname, USERS_PATH),
				},
				{
					name: "Operators",
					icon: <ShieldCheckIcon />,
					keywords: "system roles admins readers grant revoke",
					to: OPERATORS_PATH,
					active: atPath(pathname, OPERATORS_PATH),
				},
			],
		},
		...(installationAudit
			? [
					{
						label: "Activity",
						pages: [
							{
								name: "Webhooks",
								icon: <WebhookIcon />,
								keywords: "system installation notifications deliveries",
								to: SYSTEM_WEBHOOKS_PATH,
								active: atPath(pathname, SYSTEM_WEBHOOKS_PATH),
							},
							{
								name: "Audit log",
								icon: <HistoryIcon />,
								keywords: "system events activity history changes operators",
								to: SYSTEM_AUDIT_PATH,
								active: atPath(pathname, SYSTEM_AUDIT_PATH),
							},
						],
					},
				]
			: []),
		{
			label: "Observability",
			pages: OBSERVABILITY_PAGES.flatMap((page) =>
				page.view === "events"
					? []
					: [
							{
								name: page.name,
								icon: page.icon,
								keywords: "system observability telemetry",
								to: systemObservabilityPath(
									page.view,
									current !== undefined && current !== page.view
										? {
												...carried,
												q: carriedQuery(current, page.view, query, true),
											}
										: {},
								),
								active: current === page.view,
							},
						],
			),
		},
	];
}

export function useNavSections(): NavSection[] {
	const { pathname, search } = useLocation();
	const [{ env, view }] = useQueryStates(NAV_PARAMS);
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();

	const envParams: Record<string, string> = env !== null ? { env } : {};
	const hasWs = activeOrgId !== null && activeWorkspaceId !== null;
	const wsBase = hasWs ? workspacePath(activeOrgId, activeWorkspaceId) : null;
	const onObs = wsBase !== null && pathname.startsWith(`${wsBase}/observability`);
	const { carried, query } = loadPage(search, view);
	const audit = useAuditAccess(activeOrgId);
	const scopes = useMyScopes();
	const inSystem = useInSystem();

	if (inSystem) return systemSections(pathname, search, audit.installation);

	return [
		{
			pages: [
				{
					name: "Dashboard",
					icon: <LayoutGridIcon />,
					keywords: "home overview",
					to: wsBase !== null ? withEnv(wsBase, env) : undefined,
					// The service map belongs to the dashboard section.
					active: pathname === wsBase || pathname === `${wsBase}/map`,
				},
				{
					name: "Resources",
					icon: <BoxesIcon />,
					keywords: "services inventory",
					to: hasWs ? withEnv(resourcesPath(activeOrgId, activeWorkspaceId), env) : undefined,
					active: hasWs && inResourcesSection(pathname, activeOrgId, activeWorkspaceId),
				},
			],
		},
		{
			label: "Observability",
			pages: OBSERVABILITY_PAGES.map((page) => ({
				name: page.name,
				icon: page.icon,
				keywords: "observability",
				to: hasWs
					? observabilityPath(
							activeOrgId,
							activeWorkspaceId,
							page.view,
							onObs && view !== page.view
								? {
										...envParams,
										...carried,
										q: carriedQuery(view, page.view, query),
									}
								: envParams,
						)
					: undefined,
				active: onObs && view === page.view,
			})),
		},
		{
			label: "Workspace",
			pages: [
				...(hasWs && scopes.holds(activeOrgId, activeWorkspaceId, Scope.READ)
					? [
							{
								name: "Secrets",
								icon: <LockKeyholeIcon />,
								keywords: "environment credentials keys",
								to: withEnv(secretsPath(activeOrgId, activeWorkspaceId), env),
								active: pathname === secretsPath(activeOrgId, activeWorkspaceId),
							},
							{
								name: "Previews",
								icon: <GitPullRequestIcon />,
								keywords: "pull requests ephemeral environments",
								to: previewsPath(activeOrgId, activeWorkspaceId),
								active: pathname === previewsPath(activeOrgId, activeWorkspaceId),
							},
						]
					: []),
				...(hasWs && scopes.holds(activeOrgId, activeWorkspaceId, Scope.ADMIN)
					? [
							{
								name: "Webhooks",
								icon: <WebhookIcon />,
								keywords: "events subscriptions endpoints",
								to: webhooksPath(activeOrgId, activeWorkspaceId),
								active: pathname === webhooksPath(activeOrgId, activeWorkspaceId),
							},
						]
					: []),
			],
		},
		{
			label: "Organization",
			pages: [
				{
					name: "Team",
					icon: <UsersIcon />,
					keywords: "members people",
					to: activeOrgId !== null ? `/org/${activeOrgId}/team` : undefined,
					active: pathname === `/org/${activeOrgId ?? ""}/team`,
				},
				...(audit.visible && activeOrgId !== null
					? [
							{
								name: "Audit log",
								icon: <HistoryIcon />,
								keywords: "events activity history changes",
								to: auditPath(activeOrgId),
								active: pathname === auditPath(activeOrgId),
							},
						]
					: []),
				{
					name: "Tokens",
					icon: <KeyRoundIcon />,
					keywords: "api keys access",
					to: "/tokens",
					active: pathname === "/tokens",
				},
			],
		},
	];
}
