import type { Build } from "@gen/loco/build/v1/build_pb";
import { createSerializer, type inferParserType, parseAsArrayOf, parseAsString, parseAsStringLiteral } from "nuqs";
import { matchPath } from "react-router";

import { aroundWindow, AROUND_MS, msParser, windowValues, WINDOW_PARSERS } from "./obs-time";
import { SYSTEM_PATH } from "./system";
import { DAY_MS, maybeTsMs } from "./time";

export function workspacePath(orgId: string, workspaceId: string, sub = ""): string {
	const base = `/org/${orgId}/wks/${workspaceId}`;
	return sub === "" ? base : `${base}/${sub}`;
}

export const WORKSPACE_ROUTE = "/org/:orgId/wks/:workspaceId/*";

// Pages about the whole workspace, where an environment would mean nothing.
const ENVIRONMENTLESS_PAGES = new Set(["settings", "webhooks", "previews"]);

/** Whether the page shows one environment of a workspace. */
export function showsEnvironment(pathname: string): boolean {
	const match = matchPath(WORKSPACE_ROUTE, pathname);
	return match !== null && !ENVIRONMENTLESS_PAGES.has(match.params["*"]?.split("/")[0] ?? "");
}

const serializeEnv = createSerializer({ env: parseAsString });
const serializeAuditScope = createSerializer({
	res: parseAsString,
	env: parseAsString,
	event: parseAsString,
	before: parseAsString,
});

/** Where switching to a workspace leads; the audit log stays, without the old workspace's resource, environment, open event and pages. */
export function switchWorkspacePath(pathname: string, search: string, orgId: string, workspaceId: string): string {
	if (pathname === auditPath(orgId))
		return `${pathname}${serializeAuditScope(search, { res: null, env: null, event: null, before: null })}`;
	const rest = matchPath(WORKSPACE_ROUTE, pathname)?.params["*"] ?? "";
	if (rest === "" || rest.startsWith("resource/")) return workspacePath(orgId, workspaceId);
	return `${workspacePath(orgId, workspaceId, rest)}${serializeEnv(search, { env: null })}`;
}

export const ACTIVITY_PARAM = "activity";

const serializeActivity = createSerializer({ [ACTIVITY_PARAM]: parseAsString });

/** The search string that opens the Activity drawer on top of the page, for one resource's slug or all of them. */
export function activitySearch(search: string | URLSearchParams, resourceSlug = ""): string {
	return serializeActivity(search, { [ACTIVITY_PARAM]: resourceSlug });
}

export const SETTINGS_SCOPES = ["org", "workspace", "personal"] as const;
export type SettingsScope = (typeof SETTINGS_SCOPES)[number];

const serializeScope = createSerializer({ scope: parseAsStringLiteral(SETTINGS_SCOPES) });

export function settingsPath(orgId: string, workspaceId: string, scope: SettingsScope): string {
	return `${workspacePath(orgId, workspaceId, "settings")}${serializeScope({ scope })}`;
}

export function orgSettingsPath(orgId: string, workspaceId: string | null): string {
	return workspaceId !== null ? settingsPath(orgId, workspaceId, "org") : `/org/${orgId}/settings`;
}

export function auditPath(orgId: string): string {
	return `/org/${orgId}/audit`;
}

export function secretsPath(orgId: string, workspaceId: string): string {
	return workspacePath(orgId, workspaceId, "secrets");
}

export function webhooksPath(orgId: string, workspaceId: string, types?: string): string {
	const path = workspacePath(orgId, workspaceId, "webhooks");
	return types === undefined ? path : `${path}?${new URLSearchParams({ new: "1", types })}`;
}

export function previewsPath(orgId: string, workspaceId: string): string {
	return workspacePath(orgId, workspaceId, "previews");
}

export const PROFILE_PATH = "/profile";

export function accountSettingsPath(orgId: string | null, workspaceId: string | null): string {
	return orgId !== null && workspaceId !== null ? settingsPath(orgId, workspaceId, "personal") : PROFILE_PATH;
}

const serializeResourceLink = createSerializer({
	tab: parseAsString,
	env: parseAsString,
	browse: parseAsString,
	hist: parseAsString,
	build: parseAsString,
});

export function resourcePath(
	orgId: string,
	workspaceId: string,
	resourceId: string,
	link: { tab?: string; env?: string | null; browse?: string; hist?: string; build?: string } = {},
): string {
	return serializeResourceLink(workspacePath(orgId, workspaceId, `resource/${resourceId}`), link);
}

const RESOURCE_SCOPED_PARAMS = ["run", "runPage", "builds", "build", "browse", "path", "obj"];

/** Where another resource of the same workspace opens while its sibling's page stays: the same sub-path, query and hash, less the parameters that name the old resource's runs and builds. */
export function switchResourcePath(
	location: { pathname: string; search: string; hash: string },
	fromId: string,
	toId: string,
): string {
	const params = new URLSearchParams(location.search);
	for (const name of RESOURCE_SCOPED_PARAMS) params.delete(name);
	const search = params.toString();
	const segments = location.pathname.split("/");
	const at = segments.findIndex((segment, i) => segment === fromId && segments[i - 1] === "resource");
	if (at !== -1) segments[at] = toId;
	const pathname = segments.join("/");
	return `${pathname}${search === "" ? "" : `?${search}`}${location.hash}`;
}

export function withEnv(path: string, env: string | null): string {
	return serializeEnv(path, { env });
}

/** What the lines of a service map stand for. */
export const LINE_KINDS = ["variables", "traffic"] as const;
export type LineKind = (typeof LINE_KINDS)[number];
export const lineKindParser = parseAsStringLiteral(LINE_KINDS).withDefault("variables");

const serializeMapLink = createSerializer({ env: parseAsString, lines: lineKindParser });

export function serviceMapPath(
	orgId: string,
	workspaceId: string,
	env: string | null = null,
	lines: LineKind = "variables",
): string {
	return serializeMapLink(workspacePath(orgId, workspaceId, "map"), { env, lines });
}

export function resourcesPath(orgId: string, workspaceId: string): string {
	return workspacePath(orgId, workspaceId, "resources");
}

export function inResourcesSection(pathname: string, orgId: string, workspaceId: string): boolean {
	const base = workspacePath(orgId, workspaceId);
	return pathname === resourcesPath(orgId, workspaceId) || pathname.startsWith(`${base}/resource/`);
}

export const NEW_RESOURCE_PARAM = "new";
export const DRAFT_PARAM = "draft";

const serializeNewResource = createSerializer({ [NEW_RESOURCE_PARAM]: parseAsString, [DRAFT_PARAM]: parseAsString });

export function newResourcePath(
	orgId: string,
	workspaceId: string,
	params: string | Record<string, string> = {},
): string {
	return `${resourcesPath(orgId, workspaceId)}${serializeNewResource(new URLSearchParams(params), { [NEW_RESOURCE_PARAM]: "1" })}`;
}

export const NEW_JOB = "job";
/** Set while the new service or job dialog builds from a repository. */
export const NEW_SOURCE_PARAM = "from";
export const NEW_REPOSITORY = "repository";

export function newJobPath(orgId: string, workspaceId: string, params: string | Record<string, string> = {}): string {
	return `${resourcesPath(orgId, workspaceId)}${serializeNewResource(new URLSearchParams(params), { [NEW_RESOURCE_PARAM]: NEW_JOB })}`;
}

export const NEW_BUCKET = "bucket";

export function newBucketPath(
	orgId: string,
	workspaceId: string,
	params: string | Record<string, string> = {},
): string {
	return `${resourcesPath(orgId, workspaceId)}${serializeNewResource(new URLSearchParams(params), { [NEW_RESOURCE_PARAM]: NEW_BUCKET })}`;
}

export const NEW_VOLUME = "volume";

export function newVolumePath(
	orgId: string,
	workspaceId: string,
	params: string | Record<string, string> = {},
): string {
	return `${resourcesPath(orgId, workspaceId)}${serializeNewResource(new URLSearchParams(params), { [NEW_RESOURCE_PARAM]: NEW_VOLUME })}`;
}

export const NEW_DATABASE = "database";
/** The database dialog with Redis chosen. */
export const NEW_CACHE = "cache";

export function newDatabasePath(
	orgId: string,
	workspaceId: string,
	kind: typeof NEW_DATABASE | typeof NEW_CACHE,
	params: string | Record<string, string> = {},
): string {
	return `${resourcesPath(orgId, workspaceId)}${serializeNewResource(new URLSearchParams(params), { [NEW_RESOURCE_PARAM]: kind })}`;
}

export function draftSearch(search: string | URLSearchParams, draftId: string): string {
	return serializeNewResource(search, { [NEW_RESOURCE_PARAM]: null, [DRAFT_PARAM]: draftId });
}

export const OBSERVABILITY_VIEWS = ["logs", "metrics", "traces", "events"] as const;
export type ObservabilityView = (typeof OBSERVABILITY_VIEWS)[number];
export const observabilityViewParser = parseAsStringLiteral(OBSERVABILITY_VIEWS).withDefault("logs");

const SYSTEM_OBSERVABILITY_LINK = {
	...WINDOW_PARSERS,
	q: parseAsString,
	r: parseAsArrayOf(parseAsString),
	at: msParser,
	trace: parseAsString,
	span: parseAsString,
};
const OBSERVABILITY_LINK = {
	env: parseAsString,
	...SYSTEM_OBSERVABILITY_LINK,
	// What the metrics view's latency and traffic charts plot.
	percentile: parseAsString,
	traffic: parseAsString,
};

const serializeObservability = createSerializer({
	view: parseAsStringLiteral(OBSERVABILITY_VIEWS),
	...OBSERVABILITY_LINK,
});

export type ObservabilityLink = Partial<inferParserType<typeof OBSERVABILITY_LINK>>;

export function observabilityPath(
	orgId: string,
	workspaceId: string,
	view: ObservabilityView,
	link: ObservabilityLink = {},
): string {
	return `${workspacePath(orgId, workspaceId, "observability")}${serializeObservability({ view, ...link })}`;
}

const serializeSystemObservability = createSerializer(SYSTEM_OBSERVABILITY_LINK);

export const SYSTEM_OBSERVABILITY_VIEWS = ["logs", "metrics", "traces"] as const satisfies readonly ObservabilityView[];
export type SystemObservabilityView = (typeof SYSTEM_OBSERVABILITY_VIEWS)[number];

/** A page of Loco's own telemetry in System. */
export function systemObservabilityPath(
	view: SystemObservabilityView,
	link: Partial<inferParserType<typeof SYSTEM_OBSERVABILITY_LINK>> = {},
): string {
	return `${SYSTEM_PATH}/${view}${serializeSystemObservability(link)}`;
}

export function buildLogsPath(
	orgId: string,
	workspaceId: string,
	buildId: string,
	build?: Pick<Build, "createdAt" | "finishedAt">,
): string {
	const from = maybeTsMs(build?.createdAt);
	const finished = maybeTsMs(build?.finishedAt);
	return observabilityPath(orgId, workspaceId, "logs", {
		q: `build:${buildId}`,
		...(from === undefined || finished === undefined
			? { range: DAY_MS }
			: {
					from: from - AROUND_MS,
					to: Math.min(Date.now(), finished + AROUND_MS),
				}),
	});
}

/** Keep a diagnostic link on the selected incident rather than recent telemetry. */
export function logsAtHref(href: string, at: number | undefined): string {
	if (at === undefined) return href;
	const [path, search] = href.split("?");
	const params = new URLSearchParams(search);
	params.delete("range");
	const window = windowValues(aroundWindow(at, Date.now()));
	params.set("from", String(window.from));
	params.set("to", String(window.to));
	params.set("at", String(at));
	return `${path}?${params}`;
}
