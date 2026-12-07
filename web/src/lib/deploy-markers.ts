import { type DeploymentBucket, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";

import { formatCount } from "@/lib/format";
import { imageTag } from "@/lib/image";
import { formatRelative, maybeTsMs, tsMs, type TimePreferences } from "@/lib/time";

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
	only: { version: string; resource: string; createdMs: number; failed: boolean } | undefined;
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
				names: bucket.resourceNames,
				moreNames: Math.max(0, bucket.resourceCount - bucket.resourceNames.length),
				only:
					only === undefined
						? undefined
						: {
								version: only.image === "" ? only.id.slice(0, SHORT_ID) : imageTag(only.image),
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

export interface MarkerSpot {
	/** The line's position in pixels. */
	x: number;
	label: string;
	/** The deployments the marker stands for. */
	count: number;
	/** What hovering the marker shows. */
	tip: string;
}

/** A marker with the box its label fills. */
export type PlacedMarker<T extends MarkerSpot> = T & { start: number; width: number };

/** Merges markers whose labels would overlap into one at the first line, labelled with their deployment count and tipped with each one's tip. Each label sits right of its line, or left of it past three quarters of the plot, inside [left, right]. */
export function mergeMarkers<T extends MarkerSpot>(
	spots: readonly T[],
	left: number,
	right: number,
): PlacedMarker<T>[] {
	const place = (spot: T): PlacedMarker<T> => {
		const width = spot.label.length * LABEL_CHAR_PX + LABEL_PAD_PX * 2;
		const flip = (spot.x - left) / Math.max(1, right - left) > FLIP_SHARE;
		const at = flip ? spot.x - width - LABEL_OFFSET_PX : spot.x + LABEL_OFFSET_PX;
		return { ...spot, width, start: Math.max(left, Math.min(at, right - width)) };
	};
	const merged: PlacedMarker<T>[] = [];
	for (const spot of spots.toSorted((a, b) => a.x - b.x)) {
		let next = place(spot);
		let prev = merged.at(-1);
		while (prev !== undefined && prev.start + prev.width + LABEL_GAP_PX > Math.min(next.start, next.x)) {
			merged.pop();
			const count = prev.count + next.count;
			next = place({ ...prev, count, label: deploysLabel(count), tip: `${prev.tip}\n\n${next.tip}` });
			prev = merged.at(-1);
		}
		merged.push(next);
	}
	return merged;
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
	pref: TimePreferences,
): DeployMarker[] {
	return deploySummaries(buckets).map((s) => ({
		at: Math.min(1 - EDGE, Math.max(EDGE, (s.ms - startMs) / (endMs - startMs))),
		failed: s.only === undefined ? s.failed / s.count >= BAD_SHARE : s.only.failed,
		count: s.count,
		tip: markerTip(s, nowMs, pref),
	}));
}

/** What hovering a bucket's marker shows. */
export function markerTip(s: DeploySummary, nowMs: number, pref: TimePreferences): string {
	if (s.only !== undefined) {
		const verb = s.only.failed ? "failed" : "deployed";
		return `${s.only.version}, ${s.only.resource}\n${verb} ${formatRelative(s.only.createdMs, nowMs, pref)}`;
	}
	const more = s.moreNames > 0 ? ` +${s.moreNames.toString()}` : "";
	const failed = s.failed > 0 ? `, ${s.failed.toString()} failed` : "";
	return `${s.count.toString()} deploys${failed}\n${s.names.join(", ")}${more}`;
}
