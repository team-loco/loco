import { create } from "@bufbuild/protobuf";
import { expect, test } from "bun:test";
import { PrincipalSnapshotSchema } from "@gen/loco/audit/v1/audit_pb";
import { DeploymentSchema, DeploymentStatus, DeploymentTrigger } from "@gen/loco/deployment/v1/deployment_pb";

import { rolloutHeadline, triggeredByLabel } from "@/pages/resource/deployment-progress";
import {
	deploymentActor,
	deploymentMethod,
	deploymentBuild,
	deploymentHeadline,
	deploymentImage,
	deploymentTrigger,
} from "./deployment-utils";

test("deployment attribution names the caller and how they deployed", () => {
	const deployment = create(DeploymentSchema, {
		requestedBy: create(PrincipalSnapshotSchema, {
			type: "user",
			name: "Nikhil Kumar",
			credentialType: "cli_session",
		}),
	});
	expect([deploymentActor(deployment), deploymentMethod(deployment)]).toEqual(["Nikhil Kumar", "CLI"]);
	deployment.requestedBy = create(PrincipalSnapshotSchema, {
		type: "api_token",
		name: "release-token",
		credentialType: "api_token",
	});
	expect([deploymentActor(deployment), deploymentMethod(deployment)]).toEqual(["release-token", "API token"]);
	deployment.requestedBy = create(PrincipalSnapshotSchema, {
		type: "api_token",
		credentialType: "api_token",
	});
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

const SHA = "0123456789abcdef0123456789abcdef01234567";

test("a push deployment has its own trigger, headline and rollout wording", () => {
	const commit = { sha: SHA };
	const requestedBy = create(PrincipalSnapshotSchema, {
		type: "system",
		name: "octocat",
		credentialType: "none",
	});
	const rows: [DeploymentTrigger, string, string, string, string][] = [
		[DeploymentTrigger.DEPLOY, "Deploy", "Deploy 0123456", "Deployed", "Triggered by octocat"],
		[DeploymentTrigger.PUSH, "Push", "Push 0123456", "Deployed push", "Pushed by octocat (0123456)"],
	];
	for (const [trigger, label, headline, done, by] of rows) {
		const d = create(DeploymentSchema, {
			trigger,
			commit,
			requestedBy,
			status: DeploymentStatus.RUNNING,
		});
		expect([deploymentTrigger(d), deploymentHeadline(d), rolloutHeadline(d, 1000).title, triggeredByLabel(d)]).toEqual([
			label,
			headline,
			done,
			by,
		]);
	}
});

test("a push without a pusher or commit still reads as a push", () => {
	const d = create(DeploymentSchema, { trigger: DeploymentTrigger.PUSH });
	expect(triggeredByLabel(d)).toBe("Pushed");
});
