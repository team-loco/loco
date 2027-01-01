import { describe, expect, test } from "bun:test";
import { create } from "@bufbuild/protobuf";
import { PlacementStatus } from "@gen/loco/deployment/v1/deployment_pb";
import {
	EnvironmentStatusSchema,
	RegionStatusSchema,
	ResourceProblemSchema,
	ResourceStatus,
} from "@gen/loco/resource/v1/resource_pb";

import { failureNotice, problemRollout, rolloutState } from "./resource-status";

function region(placementStatus: PlacementStatus, readyReplicas: number) {
	return create(RegionStatusSchema, { region: "us-va-1", placementStatus, readyReplicas, desiredReplicas: 2 });
}

describe("rolloutState", () => {
	test("a serving region rolling out a newer deployment is updating", () => {
		expect(rolloutState([region(PlacementStatus.DEPLOYING, 2)])).toBe("updating");
		expect(rolloutState([region(PlacementStatus.PENDING, 1)])).toBe("updating");
	});

	test("a stopped deployment over serving replicas is a failed update", () => {
		expect(rolloutState([region(PlacementStatus.FAILED, 2)])).toBe("failed");
	});

	test("a failed update outranks a rollout in another region", () => {
		expect(rolloutState([region(PlacementStatus.DEPLOYING, 2), region(PlacementStatus.FAILED, 2)])).toBe("failed");
	});

	test("nothing marks a settled region or one that serves nothing", () => {
		expect(rolloutState([region(PlacementStatus.RUNNING, 2)])).toBeUndefined();
		expect(rolloutState([region(PlacementStatus.DEGRADED, 1)])).toBeUndefined();
		expect(rolloutState([region(PlacementStatus.DEPLOYING, 0)])).toBeUndefined();
		expect(rolloutState([region(PlacementStatus.FAILED, 0)])).toBeUndefined();
		expect(rolloutState([])).toBeUndefined();
	});
});

describe("problemRollout", () => {
	const problem = (status: ResourceStatus, placementStatus: PlacementStatus) =>
		create(ResourceProblemSchema, { status, placementStatus });

	test("a degraded region whose newer placement failed or is rolling out names the rollout", () => {
		expect(problemRollout(problem(ResourceStatus.DEGRADED, PlacementStatus.FAILED))).toBe("failed");
		expect(problemRollout(problem(ResourceStatus.DEGRADED, PlacementStatus.DEPLOYING))).toBe("updating");
	});

	test("a region that serves nothing has no rollout", () => {
		expect(problemRollout(problem(ResourceStatus.UNAVAILABLE, PlacementStatus.FAILED))).toBeUndefined();
		expect(problemRollout(problem(ResourceStatus.UNKNOWN, PlacementStatus.FAILED))).toBeUndefined();
	});

	test("a region with a settled placement has no rollout", () => {
		expect(problemRollout(problem(ResourceStatus.DEGRADED, PlacementStatus.RUNNING))).toBeUndefined();
	});
});

test("only a degraded or unavailable resource shows its failing region's message", () => {
	const status = (value: ResourceStatus) =>
		create(EnvironmentStatusSchema, {
			status: value,
			regions: [{ region: "r", status: value, message: "down", detail: "why" }],
		});
	const failure = { message: "down", detail: "why" };
	expect(failureNotice(status(ResourceStatus.DEGRADED))).toEqual(failure);
	expect(failureNotice(status(ResourceStatus.UNAVAILABLE))).toEqual(failure);
	expect(failureNotice(status(ResourceStatus.DELETING))).toEqual(failure);
	expect(failureNotice(status(ResourceStatus.HEALTHY))).toBeNull();
	expect(failureNotice(undefined)).toBeNull();
});

test("a multi-region resource shows the failing region, not a healthy one's message", () => {
	const healthy = {
		region: "a",
		status: ResourceStatus.HEALTHY,
		message: "fine",
		detail: "",
	};
	const down = {
		region: "b",
		status: ResourceStatus.UNAVAILABLE,
		message: "down",
		detail: "",
	};
	const environment = create(EnvironmentStatusSchema, {
		status: ResourceStatus.DEGRADED,
		regions: [healthy, down],
	});
	expect(failureNotice(environment)).toEqual({ message: "down", detail: "" });
});
