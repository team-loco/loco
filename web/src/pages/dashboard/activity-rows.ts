import {
	ActivityKind,
	ActivityState,
	type ActivityBucket,
	type ActivityEvent,
} from "@gen/loco/activity/v1/activity_pb";
import type { Build } from "@gen/loco/build/v1/build_pb";
import type { Deployment } from "@gen/loco/deployment/v1/deployment_pb";
import type { JobRun } from "@gen/loco/deployment/v1/job_pb";

import { DAY_MS, readyMs, tsMs } from "@/lib/time";
import { seriesColor } from "@/pages/observability/series-color";

import { shortSpan } from "./widgets";
import { failuresFirst, groupRollouts, rolloutReady, type Rollout } from "./rollouts";

/** How many of the newest events one read loads, the API's largest page. */
export const ACTIVITY_LOAD = 200;
export const HALF_HOUR_MS = 30 * 60_000;
/** The buckets the chart splits a span into; the one in progress comes on top. */
const SPAN_BUCKETS = 48;
/** The longest window the API reads. */
const MAX_WINDOW_MS = 30 * DAY_MS;

export type KindKey = "deployments" | "builds" | "runs";

export interface KindInfo {
	key: KindKey;
	kind: ActivityKind;
	label: string;
	noun: string;
	/** The chart colour of the kind when several are drawn. */
	color: string;
}

/** The kinds in the order the chips list them and the chart stacks them. */
export const ACTIVITY_KINDS: readonly KindInfo[] = [
	{
		key: "deployments",
		kind: ActivityKind.DEPLOYMENT,
		label: "Deployments",
		noun: "deployments",
		color: seriesColor(0),
	},
	{ key: "builds", kind: ActivityKind.BUILD, label: "Builds", noun: "builds", color: seriesColor(1) },
	{ key: "runs", kind: ActivityKind.JOB_RUN, label: "Job runs", noun: "job runs", color: seriesColor(2) },
];

export const KIND_KEYS = ACTIVITY_KINDS.map((k) => k.key);

export function kindInfo(kind: ActivityKind): KindInfo | undefined {
	return ACTIVITY_KINDS.find((k) => k.kind === kind);
}

/** The kinds a stored list shows: deployments when it names none this version knows. */
export function shownKinds(stored: readonly ActivityKind[]): KindInfo[] {
	const kinds = ACTIVITY_KINDS.filter((k) => stored.includes(k.kind));
	return kinds.length === 0 ? [ACTIVITY_KINDS[0]!] : kinds;
}

/** The kinds the address names, in the chips' order; undefined when it names none. */
export function kindsFromKeys(keys: readonly string[] | null): KindInfo[] | undefined {
	const kinds = ACTIVITY_KINDS.filter((k) => keys?.includes(k.key) === true);
	return kinds.length === 0 ? undefined : kinds;
}

export function onlyDeployments(kinds: readonly KindInfo[]): boolean {
	return kinds.length === 1 && kinds[0]!.kind === ActivityKind.DEPLOYMENT;
}

/** The widget's title: Deployments while only they are shown. */
export function activityTitle(kinds: readonly KindInfo[]): string {
	return onlyDeployments(kinds) ? "Deployments" : "Activity";
}

/** What the shown kinds are called in a sentence. */
export function activityNoun(kinds: readonly KindInfo[]): string {
	if (kinds.length === 1) return kinds[0]!.noun;
	return "activity";
}

/** How often a read polls: fast while any of its events is in progress. */
export function pollFor(events: readonly ActivityEvent[] | undefined, fastMs: number, slowMs: number): number {
	return events?.some((e) => e.state === ActivityState.IN_PROGRESS) === true ? fastMs : slowMs;
}

export type TabKey = "all" | "progress" | "succeeded" | "failed";

export const ACTIVITY_TABS: readonly { value: TabKey; label: string; states: readonly ActivityState[] }[] = [
	{ value: "all", label: "All", states: [] },
	{ value: "progress", label: "In progress", states: [ActivityState.IN_PROGRESS] },
	{ value: "succeeded", label: "Succeeded", states: [ActivityState.SUCCEEDED] },
	{ value: "failed", label: "Failed", states: [ActivityState.FAILED] },
];

export const TAB_KEYS = ACTIVITY_TABS.map((t) => t.value);

/** The states a tab lists; empty for all of them. */
export function tabStates(tab: string): ActivityState[] {
	return [...(ACTIVITY_TABS.find((t) => t.value === tab)?.states ?? [])];
}

/** The events of each tab over the buckets given; All counts every state. */
export function tabCounts(buckets: readonly ActivityBucket[]): Record<TabKey, number> {
	const counts: Record<TabKey, number> = { all: 0, progress: 0, succeeded: 0, failed: 0 };
	for (const { count, state } of buckets.flatMap((b) => b.counts)) {
		counts.all += count;
		const tab = ACTIVITY_TABS.find((t) => t.states.includes(state));
		if (tab !== undefined) counts[tab.value] += count;
	}
	return counts;
}

/** The buckets of a picked bar, or of every bar. */
export function pickedBuckets(
	buckets: readonly ActivityBucket[],
	window: ActivityWindow,
	pickedMs: number | null,
): ActivityBucket[] {
	if (pickedMs === null) return [...buckets];
	const index = (pickedMs - window.startMs) / window.bucketMs;
	return buckets.filter((b) => b.index === index);
}

/** The charted window: `count` buckets of `bucketMs` that end with the one containing now. */
export interface ActivityWindow {
	startMs: number;
	endMs: number;
	bucketMs: number;
	count: number;
}

/** The window over the last `spanMs`, within the 30 days the API reads. */
export function activityWindow(nowMs: number, spanMs = DAY_MS): ActivityWindow {
	const bucketMs = Math.round(spanMs / SPAN_BUCKETS);
	const endMs = Math.floor(nowMs / bucketMs) * bucketMs + bucketMs;
	const count = Math.min(SPAN_BUCKETS + 1, Math.floor(MAX_WINDOW_MS / bucketMs));
	return { startMs: endMs - count * bucketMs, endMs, bucketMs, count };
}

/**
 * What a bucket read keeps on screen while it refetches: the previous counts renumbered for this window, or nothing
 * when they were counted for other kinds or another bucket size.
 */
export function keptBuckets(window: ActivityWindow, kinds: readonly ActivityKind[]) {
	const key = `${window.bucketMs.toString()}:${kinds.join()}`;
	return {
		meta: { startMs: window.startMs, key },
		placeholderData: <D extends { buckets: ActivityBucket[] }>(
			previous: D | undefined,
			previousQuery: { meta?: Record<string, unknown> | undefined } | undefined,
		): D | undefined => {
			if (previous === undefined || previousQuery?.meta?.["key"] !== key) return undefined;
			const passed = (window.startMs - Number(previousQuery.meta["startMs"])) / window.bucketMs;
			return { ...previous, buckets: shiftBuckets(previous.buckets, passed) };
		},
	};
}

/** Buckets of a window that started `passed` buckets earlier, numbered for the window that starts now. */
export function shiftBuckets<B extends { index: number }>(buckets: readonly B[], passed: number): B[] {
	return buckets.map((b) => ({ ...b, index: b.index - passed })).filter((b) => b.index >= 0);
}

/** One slice of a bar's stack. */
export interface BarSeries {
	key: string;
	label: string;
	color: string;
}

/** One bucket: how many events each series of the stack holds. */
export interface ActivityBar {
	startMs: number;
	counts: Record<string, number>;
}

const FAILED_SERIES = "failed";
const PROGRESS_SERIES = "progress";
const REST_SERIES = "rest";

/**
 * The slices of a stack from the bottom: by state for one kind; for several, canceled, superseded and missed
 * events in grey, then each kind with its failures marked.
 */
export function barSeries(kinds: readonly KindInfo[]): BarSeries[] {
	if (kinds.length === 1) {
		return [
			{ key: REST_SERIES, label: "Other", color: "var(--fg4)" },
			{ key: PROGRESS_SERIES, label: "In progress", color: "var(--info)" },
			{ key: FAILED_SERIES, label: "Failed", color: "var(--err)" },
		];
	}
	return [
		{ key: REST_SERIES, label: "Canceled or missed", color: "var(--fg4)" },
		...kinds.flatMap((k) => [
			{ key: k.key, label: k.label, color: k.color },
			{ key: `${k.key}:${FAILED_SERIES}`, label: `Failed ${k.noun}`, color: "var(--err)" },
		]),
	];
}

function seriesKey(kinds: readonly KindInfo[], kind: ActivityKind, state: ActivityState): string | undefined {
	if (kinds.length === 1) {
		if (state === ActivityState.FAILED) return FAILED_SERIES;
		return state === ActivityState.IN_PROGRESS ? PROGRESS_SERIES : REST_SERIES;
	}
	if (state === ActivityState.OTHER) return REST_SERIES;
	const info = kindInfo(kind);
	if (info === undefined) return undefined;
	return state === ActivityState.FAILED ? `${info.key}:${FAILED_SERIES}` : info.key;
}

/** One bar per bucket of the window. */
export function activityBars(
	buckets: readonly ActivityBucket[],
	window: ActivityWindow,
	kinds: readonly KindInfo[],
): ActivityBar[] {
	const byIndex = new Map(buckets.map((bucket) => [bucket.index, bucket]));
	return Array.from({ length: window.count }, (_, index) => {
		const counts: Record<string, number> = {};
		for (const c of byIndex.get(index)?.counts ?? []) {
			const key = seriesKey(kinds, c.kind, c.state);
			if (key !== undefined) counts[key] = (counts[key] ?? 0) + c.count;
		}
		return { startMs: window.startMs + index * window.bucketMs, counts };
	});
}

export function barTotal(bar: ActivityBar): number {
	return Object.values(bar.counts).reduce((sum, count) => sum + count, 0);
}

/** How tall each series of a bar is: the whole bar is the square root of its total, split by count. */
export function barHeights(bar: ActivityBar): Record<string, number> {
	const total = barTotal(bar);
	const unit = total === 0 ? 0 : Math.sqrt(total) / total;
	return Object.fromEntries(Object.entries(bar.counts).map(([key, count]) => [key, count * unit]));
}

/** The chart's three time labels: how long ago the window began, its middle, and now. */
export function windowLabels(spanMs: number): [string, string, string] {
	return [`${shortSpan(spanMs)} ago`, `${shortSpan(spanMs / 2)} ago`, "now"];
}

/** A deployment row, a rollout's summary or one of its resources, a build, or a job run, with its resource. */
export type ActivityRow = { id: string; resourceId: string; resourceName: string } & (
	| { kind: "deployment"; deployment: Deployment; rollout?: Rollout; member?: boolean }
	| { kind: "build"; build: Build; atMs: number }
	| { kind: "run"; run: JobRun; atMs: number }
);

function deploymentRow(deployment: Deployment, id = deployment.id): ActivityRow & { kind: "deployment" } {
	return {
		kind: "deployment",
		id,
		resourceId: deployment.resourceId,
		resourceName: deployment.resourceName,
		deployment,
	};
}

/** One event as one row. */
function eventRow(event: ActivityEvent): ActivityRow | undefined {
	const atMs = tsMs(event.at);
	const { case: kind, value } = event.detail;
	if (value === undefined) return undefined;
	const base = { id: value.id, resourceId: value.resourceId, resourceName: value.resourceName };
	switch (kind) {
		case "deployment":
			return deploymentRow(value);
		case "build":
			return { ...base, kind: "build", build: value, atMs };
		case "jobRun":
			return { ...base, kind: "run", run: value, atMs };
	}
}

/** Every event as its own row, as listed. */
export function plainRows(events: readonly ActivityEvent[]): ActivityRow[] {
	return events.flatMap((event) => eventRow(event) ?? []);
}

/** Whether the opened row's deployment is one of this rollout's. */
export function isOpen(rollout: Rollout, openId: string | null): boolean {
	return rollout.deployments.some((d) => d.id === openId);
}

function rolloutRows(rollout: Rollout, openId: string | null): ActivityRow[] {
	const lead = rollout.deployments[0]!;
	if (rollout.deployments.length === 1 && !rollout.cut) return [deploymentRow(lead)];
	const summary: ActivityRow = { ...deploymentRow(lead, `rollout-${rollout.id}`), rollout };
	if (!isOpen(rollout, openId)) return [summary];
	return [
		summary,
		...failuresFirst(rollout.deployments).map((deployment): ActivityRow => ({
			...deploymentRow(deployment),
			member: true,
		})),
	];
}

/**
 * The newest `limit` rows of a list: its deployments grouped into rollouts, and its builds and runs, ordered by
 * the time each shows. `more` says that older events exist than the ones given.
 */
export function rolloutActivityRows(
	events: readonly ActivityEvent[],
	more: boolean,
	limit: number,
	openId: string | null,
): ActivityRow[] {
	const deployments = events.flatMap((e) => (e.detail.case === "deployment" ? [e.detail.value] : []));
	const timed: { atMs: number; rows: ActivityRow[] }[] = groupRollouts(deployments, more).map((rollout) => ({
		atMs: readyMs(rolloutReady(rollout)) ?? tsMs(rollout.deployments[0]!.createdAt),
		rows: rolloutRows(rollout, openId),
	}));
	for (const event of events) {
		const row = event.detail.case === "deployment" ? undefined : eventRow(event);
		if (row !== undefined) timed.push({ atMs: tsMs(event.at), rows: [row] });
	}
	return timed
		.toSorted((a, b) => b.atMs - a.atMs)
		.slice(0, limit)
		.flatMap((item) => item.rows);
}
