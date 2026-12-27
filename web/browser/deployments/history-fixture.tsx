import { Code, ConnectError } from "@connectrpc/connect";
import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { BuildSchema, BuildService, BuildStatus } from "@gen/loco/build/v1/build_pb";
import {
	DeploymentSchema,
	DeploymentService,
	DeploymentStatus,
	PlacementStatus,
	type ListDeploymentsResponse,
} from "@gen/loco/deployment/v1/deployment_pb";
import { ResourceSchema, ResourceService, ResourceStatus, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { ObservabilityService, LogLevel } from "@gen/loco/observability/v1/observability_pb";
import { dashboardApi, setup } from "../dashboard/dashboard-fixture";
import type { Held } from "../fixture";

export const digest = `sha256:${"7c41e9b2".repeat(8)}`;
export const principal = {
	type: "user",
	id: "owner-1",
	name: "Olivia Owner",
	email: "owner@example.test",
	credentialType: "cli_session",
};
/** Synthetic history and log answers; persisted pagination and build association stay in Python. */
export function historyFixture() {
	const builds = [
		BuildStatus.AWAITING_UPLOAD,
		BuildStatus.RUNNING,
		BuildStatus.SUCCEEDED,
		BuildStatus.FAILED,
		BuildStatus.CANCELED,
		BuildStatus.SUCCEEDED,
	].map((status, i) =>
		create(BuildSchema, {
			id: `build-${String(i).padStart(8, "0")}`,
			resourceId: "res-0",
			originEnvironmentId: "env-1",
			status,
			platform: "linux/amd64",
			imageRepository: "example.invalid/browser-pilot",
			imageDigest: status === BuildStatus.SUCCEEDED ? digest : "",
			message: status === BuildStatus.FAILED ? "RUN go build ./cmd/api exited with code 1" : "",
			gitCommitMessage: i === 2 ? "Add the release checklist" : "",
			...(i === 2 ? { dockerfilePath: "ci/Dockerfile" } : {}),
			requestedBy: principal,
			createdAt: timestampFromMs(Date.now() - 3 * 86400000 - i * 60000),
			startedAt: i === 0 ? undefined : timestampFromMs(Date.now() - 3 * 86400000 - i * 60000),
			finishedAt: i < 2 ? undefined : timestampFromMs(Date.now() - 3 * 86400000 - i * 60000 + 108000),
		}),
	);
	const deployments = Array.from({ length: 121 }, (_, i) =>
		create(DeploymentSchema, {
			id: `deploy-${String(i).padStart(8, "0")}`,
			resourceId: "res-0",
			environmentId: "env-1",
			status: i === 0 ? DeploymentStatus.RUNNING : DeploymentStatus.SUPERSEDED,
			createdAt: timestampFromMs(Date.now() - (i + 1) * 60000),
			startedAt: i === 3 ? undefined : timestampFromMs(Date.now() - i * 60000),
			requestedBy: principal,
			commit: {
				sha: i === 0 ? "7c41e9a".padEnd(40, "0") : "b2c3d4e".padEnd(40, "0"),
				dirty: i === 0,
				message: i === 1 ? "Add the release checklist" : "",
			},
			placements: [
				{
					region: "us-ca-1",
					live: i === 0,
					status: i === 0 ? PlacementStatus.RUNNING : PlacementStatus.SUPERSEDED,
				},
			],
			spec: {
				spec: {
					case: "service",
					value: {
						platform: "linux/amd64",
						observability: { injectOtel: true, traceSampling: 100 },
						port: 8080,
						build: {
							type: i === 1 ? "dockerfile" : "image",
							image: `example.invalid/browser-pilot:release-${String(i + 1).padStart(3, "0")}@sha256:${String(i)}${"a".repeat(300)}`,
							buildId: i === 1 ? builds[2]?.id : "",
						},
						regions: {
							"us-ca-1": {
								cpu: "100m",
								memory: "128Mi",
								minReplicas: 1,
								maxReplicas: 1,
							},
						},
					},
				},
			},
		}),
	);
	const resource = create(ResourceSchema, {
		id: "res-0",
		workspaceId: "wks-1",
		slug: "history-pilot",
		name: "history-pilot",
		type: ResourceType.SERVICE,
		environments: [
			{
				environmentId: "env-1",
				spec: {
					spec: {
						case: "service",
						value: {
							routing: { port: 8080 },
							regions: {
								"us-ca-1": {
									enabled: true,
									cpu: "100m",
									memory: "128Mi",
									minReplicas: 1,
									maxReplicas: 1,
								},
							},
						},
					},
				},
			},
		],
		environmentStatuses: [
			{
				environmentId: "env-1",
				environmentSlug: "production",
				status: ResourceStatus.HEALTHY,
				regions: [
					{
						region: "us-ca-1",
						deploymentId: deployments[0]!.id,
						servingDeploymentId: deployments[0]!.id,
						lastGoodDeploymentId: deployments[1]!.id,
						desiredReplicas: 1,
						readyReplicas: 1,
					},
				],
			},
		],
	});
	const state = {
		failNext: false,
		held: undefined as Held<ListDeploymentsResponse> | undefined,
	};
	const api = dashboardApi()
		.on(ResourceService, {
			getResource: () => ({ resource }),
			listWorkspaceResources: (request) => {
				const matching = request.type === ResourceType.UNSPECIFIED || request.type === resource.type ? [resource] : [];
				return { resources: matching, totalCount: matching.length };
			},
		})
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [
					{
						id: "env-1",
						workspaceId: "wks-1",
						slug: "production",
						name: "production",
					},
					{
						id: "env-2",
						workspaceId: "wks-1",
						slug: "staging",
						name: "staging",
					},
				],
			}),
		})
		.on(DeploymentService, {
			listDeployments: async (request) => {
				if (request.pageToken !== "" && state.failNext) {
					state.failNext = false;
					throw new ConnectError("Pilot page failure", Code.Unavailable);
				}
				if (request.pageToken !== "" && state.held !== undefined) return await state.held.response;
				let rows = deployments;
				if (request.buildId !== "")
					rows = rows.filter(
						(d) => d.spec?.spec.case === "service" && d.spec.spec.value.build?.buildId === request.buildId,
					);
				if (request.environmentId === "env-2") rows = [];
				const start = Number(request.pageToken || 0);
				const end = start + (request.pageSize || 10);
				return {
					deployments: rows.slice(start, end),
					totalCount: rows.length,
					nextPageToken: end < rows.length ? String(end) : "",
				};
			},
			getDeployment: (request) => ({
				deployment: deployments.find((d) => d.id === request.deploymentId),
			}),
		})
		.on(BuildService, {
			listBuilds: (request) => {
				const start = Number(request.pageToken || 0);
				return {
					builds: builds.filter((b) => b.originEnvironmentId === request.originEnvironmentId).slice(start, start + 5),
					totalCount: 6,
					nextPageToken: start === 0 ? "5" : "",
				};
			},
			getBuild: (request) => ({
				build: builds.find((b) => b.id === request.buildId),
			}),
			cancelBuild: () => ({}),
		})
		.on(ObservabilityService, {
			queryLogs: () => ({
				entries: [
					{
						timestamp: timestampFromMs(Date.now() - 3 * 86400000),
						level: LogLevel.ERROR,
						body: "Pilot build step failed",
					},
				],
			}),
			async *tailLogs() {},
		});
	return { api, state, deployments, builds, resource };
}
export async function renderHistory(fixture = historyFixture()) {
	return { ...(await setup("resource", [1280, 900], fixture.api)), ...fixture };
}
