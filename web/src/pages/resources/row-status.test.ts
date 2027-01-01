import { create } from "@bufbuild/protobuf";
import { ResourceSchema, ResourceStatus, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { PlacementStatus } from "@gen/loco/deployment/v1/deployment_pb";
import { JobRunOutcome, JobRunSchema } from "@gen/loco/deployment/v1/job_pb";
import { expect, test } from "bun:test";

import { resourceStatusStyle } from "@/components/design/StatusBadge";

import { isTrouble, rowStatus, troubledRegions } from "./row-status";

function job(schedule: string, health: ResourceStatus, paused = false) {
	return create(ResourceSchema, {
		type: ResourceType.JOB,
		environments: [{ environmentId: "env", spec: { spec: { case: "job", value: { schedule, paused } } } }],
		environmentStatuses: [{ environmentId: "env", status: health, regions: [{ region: "x" }] }],
	});
}

test.each([
	["a paused job reads Paused", job("@daily", ResourceStatus.PAUSED, true), "Paused"],
	["a manual job reads Manual", job("", ResourceStatus.HEALTHY), "Manual"],
	["a job with no runs reads Scheduled", job("@daily", ResourceStatus.HEALTHY), "Scheduled"],
])("%s", (_, resource, label) => {
	expect(rowStatus(resource, "env")?.label).toBe(label);
});

test("a degraded job whose last run passed reads Degraded", () => {
	const run = create(JobRunSchema, { outcome: JobRunOutcome.SUCCEEDED });
	expect(rowStatus(job("@daily", ResourceStatus.DEGRADED), "env", run)?.label).toBe("Degraded");
});

test("a resource with nothing in the environment has no status", () => {
	expect(rowStatus(job("@daily", ResourceStatus.HEALTHY), "other")).toBeUndefined();
});

const region = (name: string, status: ResourceStatus, placementStatus = PlacementStatus.RUNNING) => ({
	region: name,
	status,
	placementStatus,
	readyReplicas: 1,
});
const serviceIn = (status: ResourceStatus, regions: ReturnType<typeof region>[]) =>
	create(ResourceSchema, {
		type: ResourceType.SERVICE,
		environmentStatuses: [{ environmentId: "env", status, regions }],
	});

test.each([
	[
		"a failed update names its region, not a degraded one",
		serviceIn(ResourceStatus.DEGRADED, [
			region("us", ResourceStatus.HEALTHY, PlacementStatus.FAILED),
			region("eu", ResourceStatus.DEGRADED),
		]),
		"Update failed",
		["us"],
	],
	[
		"a failed update is named while every region is healthy",
		serviceIn(ResourceStatus.HEALTHY, [
			region("us", ResourceStatus.HEALTHY, PlacementStatus.FAILED),
			region("eu", ResourceStatus.HEALTHY),
		]),
		"Update failed",
		["us"],
	],
	[
		"a degraded service names the degraded region",
		serviceIn(ResourceStatus.DEGRADED, [region("us", ResourceStatus.HEALTHY), region("eu", ResourceStatus.DEGRADED)]),
		"Degraded",
		["eu"],
	],
	[
		"a problem in every region names none",
		serviceIn(ResourceStatus.DEGRADED, [region("us", ResourceStatus.DEGRADED), region("eu", ResourceStatus.DEGRADED)]),
		"Degraded",
		[],
	],
	[
		"a volume deleted while it grows reads Being deleted",
		serviceIn(ResourceStatus.DELETING, [region("us", ResourceStatus.DELETING, PlacementStatus.DEPLOYING)]),
		"Being deleted",
		[],
	],
	[
		"a deletion in some regions names none",
		serviceIn(ResourceStatus.DELETING, [region("us", ResourceStatus.HEALTHY), region("eu", ResourceStatus.DELETING)]),
		"Being deleted",
		[],
	],
])("%s", (_, resource, label, regions) => {
	expect(rowStatus(resource, "env")?.label).toBe(label);
	expect(troubledRegions(resource, "env")).toEqual(regions);
});

test("a deletion is no trouble, and a failing resource is", () => {
	expect(isTrouble(resourceStatusStyle(ResourceStatus.DELETING))).toBe(false);
	expect(isTrouble(resourceStatusStyle(ResourceStatus.DEGRADED))).toBe(true);
});
