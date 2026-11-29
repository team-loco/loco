import { create } from "@bufbuild/protobuf";
import { expect, test } from "bun:test";
import { PrincipalSnapshotSchema } from "@gen/loco/audit/v1/audit_pb";
import { DeploymentSchema } from "@gen/loco/deployment/v1/deployment_pb";

import { deploymentActor, deploymentMethod, deploymentBuild, deploymentImage } from "./deployment-utils";

test("deployment attribution names the caller and how they deployed", () => {
	const deployment = create(DeploymentSchema, {
		requestedBy: create(PrincipalSnapshotSchema, { type: "user", name: "Nikhil Kumar", credentialType: "cli_session" }),
	});
	expect([deploymentActor(deployment), deploymentMethod(deployment)]).toEqual(["Nikhil Kumar", "CLI"]);
	deployment.requestedBy = create(PrincipalSnapshotSchema, {
		type: "api_token",
		name: "release-token",
		credentialType: "api_token",
	});
	expect([deploymentActor(deployment), deploymentMethod(deployment)]).toEqual(["release-token", "API token"]);
	deployment.requestedBy = create(PrincipalSnapshotSchema, { type: "api_token", credentialType: "api_token" });
	expect(deploymentActor(deployment)).toBe("Deleted token");
});

test("deployment labels read the same build from summary and full views", () => {
	const build = {
		type: "dockerfile",
		image: "example.test/app:release",
		buildId: "source-build",
	};
	const summary = create(DeploymentSchema, { build });
	const full = create(DeploymentSchema, {
		spec: { spec: { case: "service", value: { build } } },
	});
	for (const deployment of [summary, full]) {
		expect(deploymentImage(deployment)).toBe(build.image);
		expect(deploymentBuild(deployment)?.buildId).toBe(build.buildId);
	}
});
