import { type DeploymentBucket, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";

import { formatCount } from "@/lib/format";
import { imageTag } from "@/lib/image";
import { formatRelative, maybeTsMs, tsMs } from "@/lib/time";

const EDGE = 0.015;
const BAD_SHARE = 0.3;
const SHORT_ID = 8;
const FLIP_SHARE = 0.75;
const LABEL_CHAR_PX = 6;
const LABEL_OFFSET_PX = 5;
const LABEL_GAP_PX = 4;

/** Space between a marker label's box edge and its text. */
export const LABEL_PAD_PX = 3;

/** The most resource names a marker's tip lists. */
export const MARKER_NAMES = 3;

/** A bucket of deployments as charts show it. */
export interface DeploySummary {
	/** The deployments' mean creation time. */
	ms: number;
	count: number;
	failed: number;
	/** The resource names the bucket lists, and how many more it deployed. */
	names: string[];
	moreNames: number;
	/** The bucket's deployment when it holds exactly one. */
	only: { version: string; imageLabel: string; resource: string; createdMs: number; failed: boolean } | undefined;
}

/** The summary of each bucket with a mean creation time. */
export function deploySummaries(buckets: readonly DeploymentBucket[]): DeploySummary[] {
	return buckets.flatMap((bucket) => {
		const ms = maybeTsMs(bucket.meanCreatedAt);
		if (ms === undefined) return [];
		const only = bucket.deploymentCount === 1 ? bucket.onlyDeployment : undefined;
		return [
			{
				ms,
				count: bucket.deploymentCount,
				failed: bucket.statusCounts.find((c) => c.status === DeploymentStatus.FAILED)?.count ?? 0,
				names: only === undefined ? bucket.resourceNames : [],
				moreNames: only === undefined ? Math.max(0, bucket.resourceCount - bucket.resourceNames.length) : 0,
				only:
					only === undefined
						? undefined
						: {
								version: only.image === "" ? only.id.slice(0, SHORT_ID) : imageTag(only.image),
								imageLabel: only.image === "" ? "Deployment" : "Image",
								resource: only.resourceName,
								createdMs: tsMs(only.createdAt),
								failed: only.status === DeploymentStatus.FAILED,
							},
			},
		];
	});
}

/** A bucket's chart label: a lone deployment's version or short ID, else the deployment count. */
export function summaryLabel(s: DeploySummary): string {
	return s.only?.version ?? deploysLabel(s.count);
}

/** The label of a marker holding several deployments. */
export function deploysLabel(count: number): string {
	return `${formatCount(count)} ${count === 1 ? "deploy" : "deploys"}`;
}

/** Lines describing one deployment in a marker's tip. */
export type TipEntry = readonly string[];

/** Lines a lone deployment contributes to a marker's tip. */
function summaryEntries(s: DeploySummary, nowMs: number): TipEntry[] {
	if (s.only === undefined) return [];
	const lines = [`Resource ${s.only.resource}`, `${s.only.imageLabel} ${s.only.version}`];
	const verb = s.only.failed ? "Failed" : "Deployed";
	return [[...lines, `${verb} ${formatRelative(s.only.createdMs, nowMs, { past: true })}`]];
}

/** What hovering a marker shows: the deployment count, the first few lone deployments with how many more there are, then the resources of grouped deployments and how many more the API left out. */
export function groupTip(
	count: number,
	failed: number,
	entries: readonly TipEntry[],
	resources: readonly string[],
	moreResources: number,
): string {
	const shown = entries.slice(0, MARKER_NAMES);
	const header = count === 1 ? [] : [[deploysLabel(count), ...(failed > 0 ? [`${formatCount(failed)} failed`] : [])]];
	const more = entries.length > shown.length ? [[`and ${formatCount(entries.length - shown.length)} more`]] : [];
	const names = [
		...resources.map((name) => `Resource ${name}`),
		...(moreResources > 0 ? [`and ${formatCount(moreResources)} more resources`] : []),
	];
	return [...header, ...shown, ...more, ...(names.length > 0 ? [names] : [])]
		.map((block) => block.join("\n"))
		.join("\n\n");
}

export interface MarkerSpot {
	/** The line's position in pixels. */
	x: number;
	label: string;
	/** The deployments the marker stands for. */
	count: number;
	failed: number;
	/** The lone deployments the tip lists, most recent first. */
	entries: readonly TipEntry[];
	/** The resources of grouped deployments the tip lists, and how many more the API left out. */
	resources: readonly string[];
	moreResources: number;
}

/** A marker with the box its label fills and what hovering it shows. A label that would cover the one before it is empty; draw such a marker as a hover target on its line (HIT_PX wide) and list it first so labelled markers draw above it. */
export type PlacedMarker<T extends MarkerSpot> = T & { start: number; width: number; tip: string };

/** Width of the hover target on a line whose label is left out. */
export const HIT_PX = 6;

/** Merges markers whose lines fall on the same whole pixel into one labelled with the combined deployment count. Each label sits right of its line, or left of it past three quarters of the plot, inside [left, right]. */
export function mergeMarkers<T extends MarkerSpot>(
	spots: readonly T[],
	left: number,
	right: number,
): PlacedMarker<T>[] {
	const groups: T[] = [];
	for (const spot of spots.toSorted((a, b) => a.x - b.x)) {
		const prev = groups.at(-1);
		if (prev === undefined || Math.round(spot.x) !== Math.round(prev.x)) {
			groups.push(spot);
			continue;
		}
		const count = prev.count + spot.count;
		groups[groups.length - 1] = {
			...prev,
			count,
			failed: prev.failed + spot.failed,
			label: deploysLabel(count),
			entries: [...spot.entries, ...prev.entries],
			resources: [...spot.resources, ...prev.resources],
			moreResources: prev.moreResources + spot.moreResources,
		};
	}
	let edge = -Infinity;
	const placed = groups.map((group) => {
		const place = (label: string) => {
			const width = label.length * LABEL_CHAR_PX + LABEL_PAD_PX * 2;
			const flip = (group.x - left) / Math.max(1, right - left) > FLIP_SHARE;
			const at = flip ? group.x - width - LABEL_OFFSET_PX : group.x + LABEL_OFFSET_PX;
			return { label, width, start: Math.max(left, Math.min(at, right - width)) };
		};
		let box = place(group.label);
		if (box.start < edge + LABEL_GAP_PX) box = { label: "", width: 0, start: group.x };
		else edge = box.start + box.width;
		return {
			...group,
			...box,
			tip: groupTip(group.count, group.failed, group.entries, group.resources, group.moreResources),
		};
	});
	return [...placed.filter((m) => m.label === ""), ...placed.filter((m) => m.label !== "")];
}

export interface DeployMarker {
	/** Position along the sparkline, 0 to 1. */
	at: number;
	failed: boolean;
	count: number;
	tip: string;
}

/** One sparkline marker per bucket of deployments created in [startMs, endMs). */
export function deployMarkers(
	buckets: readonly DeploymentBucket[],
	startMs: number,
	endMs: number,
	nowMs: number,
): DeployMarker[] {
	return deploySummaries(buckets).map((s) => ({
		at: Math.min(1 - EDGE, Math.max(EDGE, (s.ms - startMs) / (endMs - startMs))),
		failed: s.only === undefined ? s.failed / s.count >= BAD_SHARE : s.only.failed,
		count: s.count,
		tip: groupTip(s.count, s.failed, summaryEntries(s, nowMs), s.names, s.moreNames),
	}));
}

/** The marker fields a chart merges. */
export type MarkerDetail = Pick<MarkerSpot, "label" | "count" | "failed" | "entries" | "resources" | "moreResources">;

/** A bucket's marker fields. */
export function markerSpot(s: DeploySummary, nowMs: number): MarkerDetail {
	return {
		label: summaryLabel(s),
		count: s.count,
		failed: s.failed,
		entries: summaryEntries(s, nowMs),
		resources: s.names,
		moreResources: s.moreNames,
	};
}
