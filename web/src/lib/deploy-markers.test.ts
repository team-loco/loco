import { create } from "@bufbuild/protobuf";
import { describe, expect, test } from "bun:test";
import { DeploymentBucketSchema, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";

import { HOUR_MS } from "@/lib/obs-time";
import { msToTimestamp } from "@/lib/time";

import { deployMarkers, deploySummaries, groupTip, markerSpot, mergeMarkers } from "./deploy-markers";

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
		const markers = deployMarkers([single(1), single(0)], START, END, END);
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
		);
		expect(marker?.count).toBe(3);
		expect(marker?.failed).toBe(true);
		expect(marker?.tip).toBe(
			"3 deploys\n1 failed\n\nResource web\nResource api\nResource worker\nand 2 more resources",
		);
	});

	test("names a single failed deployment's version and resource", () => {
		const [marker] = deployMarkers([single(2, DeploymentStatus.FAILED)], START, END, START + 3 * HOUR_MS);
		expect(marker?.failed).toBe(true);
		expect(marker?.tip).toBe("Resource web\nImage v2\nFailed 1h ago");
	});
});

const spot = (
	x: number,
	text: string,
	count = 1,
	failed = 0,
	entries: string[][] = [[`Resource ${text}`]],
	resources: string[] = [],
	moreResources = 0,
) => ({
	x,
	label: text,
	count,
	failed,
	entries,
	resources,
	moreResources,
});
const labels = (spots: ReturnType<typeof mergeMarkers>) => spots.map((p) => p.label);

describe("mergeMarkers", () => {
	test("keeps markers whose lines are apart and places each label right of its line", () => {
		const placed = mergeMarkers([spot(10, "v1"), spot(100, "v2")], 0, 1000);
		expect(placed.map((p) => [p.label, p.start, p.width])).toEqual([
			["v1", 15, 18],
			["v2", 105, 18],
		]);
	});

	test("merges lines on the same pixel into the combined count and lists every deployment", () => {
		const placed = mergeMarkers([spot(100, "v1"), spot(100.3, "v2"), spot(300, "v3")], 0, 1000);
		expect(placed.map(({ label, count }) => ({ label, count }))).toEqual([
			{ label: "2 deploys", count: 2 },
			{ label: "v3", count: 1 },
		]);
		expect(placed[0]?.tip).toBe("2 deploys\n\nResource v2\n\nResource v1");
	});

	test("merges lines that round to the same pixel and keeps neighbouring pixels apart", () => {
		const same = mergeMarkers([spot(100.6, "a"), spot(101.4, "b")], 0, 1000);
		expect(same.map((p) => p.count)).toEqual([2]);
		const apart = mergeMarkers([spot(100.4, "a"), spot(100.6, "b")], 0, 1000);
		expect(apart.map((p) => p.count)).toEqual([1, 1]);
		expect(mergeMarkers([spot(100, "a"), spot(102, "b")], 0, 1000)).toHaveLength(2);
	});

	test("keeps a lone deploy apart from a burst and counts each exactly", () => {
		const burst = spot(100, "22 deploys", 22, 0, [], ["web", "api", "db"], 19);
		const lone = spot(400, "v9", 1, 0, [["Resource web", "Image v9", "Deployed 13m ago"]]);
		const placed = mergeMarkers([lone, burst], 0, 1000);
		expect(placed.map(({ label, count }) => ({ label, count }))).toEqual([
			{ label: "22 deploys", count: 22 },
			{ label: "v9", count: 1 },
		]);
		expect(placed[0]?.tip).toBe("22 deploys\n\nResource web\nResource api\nResource db\nand 19 more resources");
		expect(placed[1]?.tip).toBe("Resource web\nImage v9\nDeployed 13m ago");
	});

	test("label and tip state the same count when a burst and a deploy merge", () => {
		const burst = spot(100, "22 deploys", 22, 2, [], ["web"], 3);
		const lone = spot(100.3, "v9", 1, 0, [["Resource api", "Image v9", "Deployed 1m ago"]]);
		const [group] = mergeMarkers([burst, lone], 0, 1000);
		expect(group?.label).toBe("23 deploys");
		expect(group?.tip).toBe(
			"23 deploys\n2 failed\n\nResource api\nImage v9\nDeployed 1m ago\n\nResource web\nand 3 more resources",
		);
	});

	test("leaves out a label that would cover the one before it and keeps a hover target on its line", () => {
		const placed = mergeMarkers([spot(100, "v1.4.2"), spot(110, "v1.4.3"), spot(160, "v1.4.4")], 0, 1000);
		expect(labels(placed)).toEqual(["", "v1.4.2", "v1.4.4"]);
		expect(placed[0]).toMatchObject({ x: 110, tip: "Resource v1.4.3" });
	});

	test("puts a label near the right edge left of its line and keeps it inside the plot", () => {
		expect(mergeMarkers([spot(990, "v1.4.2")], 0, 1000)[0]?.start).toBe(990 - 42 - 5);
		expect(mergeMarkers([spot(70, "v1.4.2")], 0, 100)[0]?.start).toBe(100 - 42);
	});
});

describe("groupTip", () => {
	test("gives only the count and the remainder when no deployment is listed", () => {
		expect(groupTip(22, 0, [], [], 0)).toBe("22 deploys");
	});

	test("says more resources only when the API left names out", () => {
		expect(groupTip(22, 0, [], ["web", "api"], 0)).toBe("22 deploys\n\nResource web\nResource api");
		expect(groupTip(22, 0, [], ["web", "api"], 5)).toBe(
			"22 deploys\n\nResource web\nResource api\nand 5 more resources",
		);
	});

	test("lists the first three lone deployments and counts the rest", () => {
		const entries = [["a"], ["b"], ["c"], ["d"]];
		expect(groupTip(10, 0, entries, [], 0)).toBe("10 deploys\n\na\n\nb\n\nc\n\nand 1 more");
	});
});

describe("markerSpot", () => {
	test("carries a bucket's count, failures and entries", () => {
		const [summary] = deploySummaries([single(1, DeploymentStatus.FAILED)]);
		expect(summary && markerSpot(summary, END)).toMatchObject({
			label: "v2",
			count: 1,
			entries: [["Resource web", "Image v2", "Failed 23h ago"]],
		});
	});
});
