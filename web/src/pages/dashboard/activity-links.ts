import { createSerializer, parseAsArrayOf, parseAsStringLiteral } from "nuqs";

import { msParser } from "@/lib/obs-time";
import { DAY_MS } from "@/lib/time";
import { resourcePath, withEnv, workspacePath } from "@/lib/routes";

import { KIND_KEYS, TAB_KEYS, type ActivityRow, type KindInfo, type TabKey } from "./activity-rows";

/** The time ranges the Activity page offers, and how long each is. */
export const ACTIVITY_RANGES = { "24h": DAY_MS, "7d": 7 * DAY_MS, "30d": 30 * DAY_MS } as const;
export type ActivityRange = keyof typeof ACTIVITY_RANGES;
const RANGE_KEYS = Object.keys(ACTIVITY_RANGES) as ActivityRange[];

/** The address parameters of the Activity page: the kinds shown, the status tab, the picked bar's start and the range. */
export const activityParsers = {
	range: parseAsStringLiteral(RANGE_KEYS).withDefault("24h"),
	kinds: parseAsArrayOf(parseAsStringLiteral(KIND_KEYS)),
	tab: parseAsStringLiteral(TAB_KEYS).withDefault("all"),
	at: msParser,
};

const serializeActivity = createSerializer(activityParsers);

/** The Activity page, as the widget leaves for it. */
export function activityPath(
	orgId: string,
	workspaceId: string,
	view: { env: string; kinds: readonly KindInfo[]; tab: TabKey; at: number | null },
): string {
	return serializeActivity(withEnv(workspacePath(orgId, workspaceId, "activity"), view.env), {
		kinds: view.kinds.map((k) => k.key),
		tab: view.tab,
		at: view.at,
	});
}

/** Where a row leads: a deployment's or build's place on its resource, or a job's run. */
export function activityHref(
	row: ActivityRow,
	{ orgId, workspaceId, envSlug }: { orgId: string; workspaceId: string; envSlug: string },
): string {
	const env = { env: envSlug };
	switch (row.kind) {
		case "deployment":
			return resourcePath(orgId, workspaceId, row.deployment.resourceId, env);
		case "build":
			return resourcePath(orgId, workspaceId, row.build.resourceId, { ...env, hist: "builds", build: row.build.id });
		case "run":
			return `${resourcePath(orgId, workspaceId, row.run.resourceId, env)}&run=${row.run.id}`;
	}
}
