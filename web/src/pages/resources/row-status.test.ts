import { create } from "@bufbuild/protobuf";
import { ResourceSchema, ResourceStatus, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { JobRunOutcome, JobRunSchema } from "@gen/loco/deployment/v1/job_pb";
import { expect, test } from "bun:test";

import { rowStatus } from "./row-status";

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
