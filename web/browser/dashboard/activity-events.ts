import type { MessageInitShape } from "@bufbuild/protobuf";
import { ActivityKind, ActivityState, type ActivityEventSchema } from "@gen/loco/activity/v1/activity_pb";
import { type DeploymentSchema, DeploymentStatus } from "@gen/loco/deployment/v1/deployment_pb";

const STATE_OF: Partial<Record<DeploymentStatus, ActivityState>> = {
	[DeploymentStatus.BUILDING]: ActivityState.IN_PROGRESS,
	[DeploymentStatus.DEPLOYING]: ActivityState.IN_PROGRESS,
	[DeploymentStatus.RUNNING]: ActivityState.SUCCEEDED,
	[DeploymentStatus.FAILED]: ActivityState.FAILED,
	[DeploymentStatus.DEGRADED]: ActivityState.FAILED,
};

/** The activity events of deployments, which carry the time they were created and the state their status falls in. */
export function deploymentEvents(list: readonly MessageInitShape<typeof DeploymentSchema>[]) {
	return list.map((deployment): MessageInitShape<typeof ActivityEventSchema> => ({
		at: deployment.createdAt,
		state: STATE_OF[deployment.status ?? DeploymentStatus.UNSPECIFIED] ?? ActivityState.OTHER,
		detail: { case: "deployment", value: deployment },
	}));
}

/** The buckets of deployments in the states given, by the index of their half hour. */
export function deploymentBuckets(...buckets: [index: number, ...counts: [ActivityState, number][]][]) {
	return buckets.map(([index, ...counts]) => ({
		index,
		counts: counts.map(([state, count]) => ({ kind: ActivityKind.DEPLOYMENT, state, count })),
	}));
}
