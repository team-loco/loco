import { PrincipalSnapshotSchema } from "@gen/loco/audit/v1/audit_pb";
import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import {
	BuildSourceSchema,
	type Deployment,
	DeploymentSchema,
	DeploymentStatus,
	DeploymentTrigger,
	SourceCommitSchema,
} from "@gen/loco/deployment/v1/deployment_pb";
import { describe, expect, test } from "bun:test";

import { failuresFirst, groupRollouts, rolloutProgress, rolloutReady, rolloutStatus } from "./rollouts";

const NOW = Date.UTC(2026, 0, 2, 12);
const SHA = "a".repeat(40);
const ana = { type: "user", id: "user-ana", name: "Ana" };

function dep(resource: string, minutesAgo: number, over: Partial<Deployment> = {}) {
	const deployment = create(DeploymentSchema, {
		id: `${resource}-${minutesAgo.toString()}`,
		resourceId: resource,
		resourceName: resource,
		createdAt: timestampFromMs(NOW - minutesAgo * 60_000),
		status: DeploymentStatus.RUNNING,
		trigger: DeploymentTrigger.DEPLOY,
		requestedBy: ana,
		commit: { sha: SHA },
	});
	return Object.assign(deployment, over);
}

const sizes = (deployments: ReturnType<typeof dep>[], more = false) =>
	groupRollouts(deployments, more).map((r) => r.deployments.map((d) => d.resourceId));

const image = (tag: string) => ({
	commit: undefined,
	build: create(BuildSourceSchema, { type: "image", image: `registry.example/app:${tag}` }),
});

describe("groupRollouts", () => {
	test("rollouts are ordered by when they became ready", () => {
		const ready = (minutesAgo: number) => ({ startedAt: timestampFromMs(NOW - minutesAgo * 60_000) });
		const slow = dep("api", 300, ready(1));
		const quick = dep("web", 100, ready(90));
		expect(sizes([quick, slow])).toEqual([["api"], ["web"]]);
	});

	test("a rollout is ready when its last resource is, and not while one is in flight", () => {
		const ready = (minutesAgo: number) => ({ startedAt: timestampFromMs(NOW - minutesAgo * 60_000) });
		const [done] = groupRollouts([dep("api", 1, ready(1)), dep("web", 2, ready(2))], false);
		expect(rolloutReady(done!).resourceId).toBe("api");
		const deploying = dep("web", 2, { status: DeploymentStatus.DEPLOYING });
		const [going] = groupRollouts([dep("api", 1, ready(1)), deploying], false);
		expect(rolloutReady(going!).resourceId).toBe("web");
	});

	test("deployments of one commit are one rollout", () => {
		expect(sizes([dep("api", 1), dep("web", 30), dep("worker", 70)])).toEqual([["api", "web", "worker"]]);
	});

	test("a later deployment of the commit does not join the earlier rollout", () => {
		expect(sizes([dep("api", 1), dep("web", 200)])).toEqual([["api"], ["web"]]);
	});

	test("a redeploy or rollback of the commit is its own rollout", () => {
		const redeploy = dep("api", 1, { trigger: DeploymentTrigger.REDEPLOY });
		const rollback = dep("web", 2, { trigger: DeploymentTrigger.ROLLBACK });
		expect(sizes([redeploy, rollback, dep("worker", 3)])).toEqual([["api"], ["web"], ["worker"]]);
	});

	test("a second deployment of a resource starts another rollout", () => {
		expect(sizes([dep("api", 1), dep("web", 2), dep("api", 3), dep("web", 4)])).toEqual([
			["api", "web"],
			["api", "web"],
		]);
	});

	test("another person's deployment of the commit is its own rollout", () => {
		const bo = dep("web", 2, {
			requestedBy: create(PrincipalSnapshotSchema, { type: "user", id: "user-bo", name: "Bo" }),
		});
		expect(sizes([dep("api", 1), bo])).toEqual([["api"], ["web"]]);
	});

	test("a commit with uncommitted changes joins only close deployments, never the clean commit", () => {
		const dirty = { commit: create(SourceCommitSchema, { sha: SHA, dirty: true }) };
		expect(sizes([dep("api", 1, dirty), dep("web", 2, dirty), dep("worker", 3), dep("cron", 40, dirty)])).toEqual([
			["api", "web"],
			["worker"],
			["cron"],
		]);
	});

	test("without a commit, image, person and trigger within ten minutes make a rollout", () => {
		const list = [dep("api", 1, image("v1")), dep("web", 10, image("v1")), dep("db", 11, image("v2"))];
		expect(sizes([...list, dep("worker", 25, image("v1"))])).toEqual([["api", "web"], ["db"], ["worker"]]);
	});

	test("deployments with neither a commit nor an image stay apart", () => {
		const bare = { commit: undefined };
		expect(sizes([dep("api", 1, bare), dep("web", 1, bare)])).toEqual([["api"], ["web"]]);
	});

	test("a rollout that older deployments could join is cut when more exist", () => {
		const list = [dep("api", 1), dep("web", 100, image("v1")), dep("worker", 105, image("v2"))];
		expect(groupRollouts(list, true).map((r) => r.cut)).toEqual([false, true, true]);
		expect(groupRollouts(list, false).map((r) => r.cut)).toEqual([false, false, false]);
	});
});

describe("a rollout's state", () => {
	const rollout = (...statuses: DeploymentStatus[]) => ({
		id: "r",
		cut: false,
		deployments: statuses.map((status, i) => dep(`res-${i.toString()}`, i, { status })),
	});

	test("counts the resources that became ready, superseded ones only if they did", () => {
		const r = rollout(DeploymentStatus.RUNNING, DeploymentStatus.FAILED, DeploymentStatus.SUPERSEDED);
		expect(rolloutProgress(r)).toEqual({ done: 1, failed: 1 });
		r.deployments[2]!.startedAt = timestampFromMs(NOW);
		expect(rolloutProgress(r)).toEqual({ done: 2, failed: 1 });
	});

	test("is deploying while any resource is, else failed if any did", () => {
		expect(rolloutStatus(rollout(DeploymentStatus.FAILED, DeploymentStatus.DEPLOYING))).toBe(
			DeploymentStatus.DEPLOYING,
		);
		expect(rolloutStatus(rollout(DeploymentStatus.RUNNING, DeploymentStatus.FAILED))).toBe(DeploymentStatus.FAILED);
		expect(rolloutStatus(rollout(DeploymentStatus.CANCELED))).toBe(DeploymentStatus.CANCELED);
	});

	test("lists failures, then those still going, then the rest by name", () => {
		const r = rollout(DeploymentStatus.RUNNING, DeploymentStatus.DEPLOYING, DeploymentStatus.DEGRADED);
		expect(failuresFirst(r.deployments).map((d) => d.resourceId)).toEqual(["res-2", "res-1", "res-0"]);
	});
});
