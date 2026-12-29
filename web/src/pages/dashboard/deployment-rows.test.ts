import { describe, expect, test } from "bun:test";
import { DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";

import { ALL_DEPLOYMENTS, filterStatuses } from "./deployment-rows";

describe("filters", () => {
	test("each filter lists the statuses its state groups, and all lists every status", () => {
		expect(filterStatuses("progress")).toEqual([DeploymentStatus.BUILDING, DeploymentStatus.DEPLOYING]);
		expect(filterStatuses(ALL_DEPLOYMENTS)).toEqual([]);
	});
});
