import { create } from "@bufbuild/protobuf";
import { describe, expect, test } from "bun:test";
import { DeploymentBucketSchema, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";

import { HOUR_MS } from "@/lib/obs-time";
import { msToTimestamp } from "@/lib/time";

import { deployMarkers, mergeMarkers } from "./deploy-markers";

const UTC = { zone: "utc", clock: "24" } as const;
const START = 1_760_000_000_000;
const END = START + 24 * HOUR_MS;

function single(hoursIn: number, status = DeploymentStatus.RUNNING) {
	const createdAt = msToTimestamp(START + hoursIn * HOUR_MS);
	return create(DeploymentBucketSchema, {
		deploymentCount: 1,
		meanCreatedAt: createdAt,
		statusCounts: [{ status, count: 1 }],
		resourceCount: 1,
		resourceNames: ["web"],
		onlyDeployment: { resourceName: "web", status, createdAt, image: "ghcr.io/acme/web:v2" },
	});
}

describe("deployMarkers", () => {
	test("places a marker at its bucket's mean creation time, inside the edges", () => {
		const markers = deployMarkers([single(1), single(0)], START, END, END, UTC);
		expect(markers[0]?.at).toBeCloseTo(1 / 24);
		expect(markers[1]?.at).toBeCloseTo(0.015);
	});

	test("summarizes a bucket of several deploys and flags a high failure share", () => {
		const [marker] = deployMarkers(
			[
				create(DeploymentBucketSchema, {
					deploymentCount: 3,
					meanCreatedAt: msToTimestamp(START + HOUR_MS),
					statusCounts: [
						{ status: DeploymentStatus.RUNNING, count: 2 },
						{ status: DeploymentStatus.FAILED, count: 1 },
					],
					resourceCount: 5,
					resourceNames: ["web", "api", "worker"],
				}),
			],
			START,
			END,
			END,
			UTC,
		);
		expect(marker?.count).toBe(3);
		expect(marker?.failed).toBe(true);
		expect(marker?.tip).toBe("3 deploys, 1 failed\nweb, api, worker +2");
	});

	test("names a single failed deployment's version and resource", () => {
		const [marker] = deployMarkers([single(2, DeploymentStatus.FAILED)], START, END, START + 3 * HOUR_MS, UTC);
		expect(marker?.failed).toBe(true);
		expect(marker?.tip).toBe("v2, web\nfailed 1h ago");
	});
});

const spot = (x: number, text: string, count = 1, tip = text) => ({ x, label: text, count, tip });
const labels = (spots: ReturnType<typeof mergeMarkers>) => spots.map((p) => p.label);

describe("mergeMarkers", () => {
	test("keeps markers whose labels fit apart and places each right of its line", () => {
		const placed = mergeMarkers([spot(10, "v1"), spot(100, "v2")], 0, 1000);
		expect(placed.map((p) => [p.label, p.start, p.width])).toEqual([
			["v1", 15, 18],
			["v2", 105, 18],
		]);
	});

	test("merges markers whose labels would overlap into a count that tips each one", () => {
		const placed = mergeMarkers([spot(100, "v1.4.2"), spot(60, "v1.4.1"), spot(300, "v1.5.0")], 0, 1000);
		expect(placed.map(({ x, label, count, tip }) => ({ x, label, count, tip }))).toEqual([
			spot(60, "2 deploys", 2, "v1.4.1\n\nv1.4.2"),
			spot(300, "v1.5.0"),
		]);
	});

	test("merges a label that would reach the next line instead of cutting it short", () => {
		expect(labels(mergeMarkers([spot(100, "v1.4.2"), spot(143, "v1.4.3")], 0, 1000))).toEqual(["2 deploys"]);
		expect(labels(mergeMarkers([spot(100, "v1.4.2"), spot(160, "v1.4.3")], 0, 1000))).toEqual(["v1.4.2", "v1.4.3"]);
	});

	test("adds up the deployments of merged buckets and chains the merge", () => {
		const placed = mergeMarkers([spot(10, "3 deploys", 3), spot(30, "v2"), spot(60, "v3")], 0, 1000);
		expect(placed.map(({ label, count }) => ({ label, count }))).toEqual([{ label: "5 deploys", count: 5 }]);
	});

	test("rechecks the earlier marker once a merge widens the label", () => {
		const placed = mergeMarkers([spot(800, "v1"), spot(850, "v2"), spot(860, "v3")], 0, 1000);
		expect(placed.map(({ label, count }) => ({ label, count }))).toEqual([{ label: "3 deploys", count: 3 }]);
	});

	test("puts a label near the right edge left of its line and keeps it inside the plot", () => {
		expect(mergeMarkers([spot(990, "v1.4.2")], 0, 1000)[0]?.start).toBe(990 - 42 - 5);
		expect(mergeMarkers([spot(70, "v1.4.2")], 0, 100)[0]?.start).toBe(100 - 42);
	});
});
