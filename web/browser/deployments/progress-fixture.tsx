import { ConfigService } from "@gen/loco/config/v1/config_pb";
import { create, clone } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { BuildService, BuildStatus } from "@gen/loco/build/v1/build_pb";
import {
	DeploymentSchema,
	DeploymentService,
	DeploymentStatus,
	PlacementStatus,
	HealthCheckConfigSchema,
} from "@gen/loco/deployment/v1/deployment_pb";
import { ResourceSchema, ResourceService, ResourceStatus, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { ObservabilityService, LogLevel } from "@gen/loco/observability/v1/observability_pb";
import { DomainService } from "@gen/loco/domain/v1/domain_pb";
import { dashboardApi, setup } from "../dashboard/dashboard-fixture";

export const REGION = "us-ca-1";
export const at = Date.now() - 6 * 3600000;
/** Canned snapshots used by the real resource page; live database changes stay in Python. */
export function progressFixture(
	status = DeploymentStatus.DEPLOYING,
	{ historical = false, details = "Process exited with code 1", removed = false, started = false } = {},
) {
	const previous = create(DeploymentSchema, {
		id: "deployment-previous",
		resourceId: "res-0",
		environmentId: "env-1",
		status: DeploymentStatus.RUNNING,
		specVersion: 1,
		createdAt: timestampFromMs(Date.now() - 600000),
		startedAt: timestampFromMs(Date.now() - 540000),
		placements: [{ region: REGION, live: true, status: PlacementStatus.RUNNING }],
		spec: {
			spec: {
				case: "service",
				value: {
					platform: "linux/amd64",
					observability: { injectOtel: true },
					build: { type: "image", image: `registry.example.test/progress:v1@sha256:${"1".repeat(64)}` },
					port: 8080,
					regions: { [REGION]: { cpu: "100m", memory: "128Mi", minReplicas: 2, maxReplicas: 2 } },
				},
			},
		},
	});
	const spec = clone(DeploymentSchema, previous).spec!;
	if (spec.spec.case !== "service") throw new Error("Expected service");
	spec.spec.value.build = {
		...spec.spec.value.build!,
		type: "dockerfile",
		image: `registry.example.test/progress:v2@sha256:${"2".repeat(64)}`,
		buildId: "build-1",
	};
	spec.spec.value.healthCheck = create(HealthCheckConfigSchema, {
		path: "/health",
		intervalSeconds: 10,
		timeoutSeconds: 2,
		failureThreshold: 3,
	});
	const failed = status === DeploymentStatus.FAILED;
	const current = create(DeploymentSchema, {
		id: "deployment-current",
		resourceId: "res-0",
		environmentId: "env-1",
		status,
		specVersion: 2,
		spec,
		createdAt: timestampFromMs(Date.now() - 45000),
		updatedAt: timestampFromMs(Date.now() - (historical ? 600000 : 0)),
		completedAt: historical ? timestampFromMs(Date.now() - 600000) : undefined,
		startedAt: started ? timestampFromMs(Date.now() - 5000) : undefined,
		placements: [
			{
				region: REGION,
				status: failed ? PlacementStatus.FAILED : PlacementStatus.DEPLOYING,
				live: status !== DeploymentStatus.BUILDING,
				currentRevision: 2n,
				desiredReplicas: 2,
				previousDeploymentId: previous.id,
				startedAt: started ? timestampFromMs(Date.now() - 5000) : undefined,
				problem: failed
					? {
							reason: "restarting",
							message: "A replica keeps restarting. Check its logs.",
							detail: details,
							replicaName: "progress-new-1",
							logsQuery: "@replica:progress-new-1",
							since: timestampFromMs(at),
						}
					: undefined,
				replicas: [
					...(removed
						? []
						: [
								{
									name: "progress-new-1",
									uid: "new-replica",
									node: "worker-east-3",
									placementRevision: 2n,
									deploymentId: "deployment-current",
									ready: false,
									state: failed ? "Failing" : "Starting",
									detail: failed ? "Process exited with code 1" : "Waiting for readiness",
									lastExit: failed ? { reason: "Error", exitCode: 1, finishedAt: timestampFromMs(at) } : undefined,
								},
							]),
					{
						name: "progress-old-1",
						uid: "old-1",
						node: "worker-east-1",
						placementRevision: 1n,
						deploymentId: previous.id,
						ready: true,
						state: "Serving",
						detail: "Serving the previous version",
					},
					{
						name: "progress-old-2",
						uid: "old-2",
						node: "worker-east-2",
						placementRevision: 1n,
						deploymentId: previous.id,
						ready: false,
						state: "Stopping",
						detail: "Draining requests",
						stateSince: timestampFromMs(Date.now() - 10000),
						stateDeadline: timestampFromMs(Date.now() + 50000),
					},
				],
			},
		],
	});
	const placement = current.placements[0]!;
	const activity: import("@gen/loco/deployment/v1/deployment_pb").Activity[] = [];
	const resource = create(ResourceSchema, {
		id: "res-0",
		workspaceId: "wks-1",
		name: "progress-ui",
		slug: "progress-ui",
		type: ResourceType.SERVICE,
		environments: [
			{
				environmentId: "env-1",
				spec: {
					spec: {
						case: "service",
						value: {
							routing: { port: 8080 },
							regions: { [REGION]: { enabled: true, cpu: "100m", memory: "128Mi", minReplicas: 2, maxReplicas: 2 } },
						},
					},
				},
			},
		],
		environmentStatuses: [
			{
				environmentId: "env-1",
				environmentSlug: "production",
				status: failed ? ResourceStatus.DEGRADED : ResourceStatus.DEPLOYING,
				regions: [
					{
						region: REGION,
						deploymentId: current.id,
						servingDeploymentId: previous.id,
						lastGoodDeploymentId: previous.id,
						status: failed ? ResourceStatus.DEGRADED : ResourceStatus.DEPLOYING,
						statusSince: timestampFromMs(at),
						message: placement.problem === undefined ? "" : `${placement.problem.message} ${placement.problem.detail}`,
						placementStatus: placement.status,
						desiredReplicas: 2,
						readyReplicas: 1,
						replicas: placement.replicas,
					},
				],
			},
		],
	});
	const api = dashboardApi().on(ConfigService, {
		getConfig: () => ({
			serviceDefaults: {
				cpu: "100m",
				memory: "128Mi",
				minReplicas: 2,
				maxReplicas: 2,
				observability: { injectOtel: true },
			},
			historyRetention: { events: { seconds: 604800n } },
		}),
	});
	const end = api.hold<never>();
	api
		.on(ResourceService, {
			getResource: () => ({ resource }),
			listWorkspaceResources: () => ({ resources: [resource], totalCount: 1 }),
			getResourceEnv: () => ({}),
			listResourceOutputs: () => ({}),
		})
		.on(DomainService, { listAppDomains: () => ({}) })
		.on(DeploymentService, {
			listDeployments: () => ({ deployments: [current, previous], totalCount: 2 }),
			getDeployment: (request) => ({ deployment: request.deploymentId === current.id ? current : previous }),
			getDeploymentCancelImpact: () => ({}),
			cancelDeployment: () => ({}),
			createDeployment: () => ({}),
			async *watchDeployment(request) {
				yield await Promise.resolve({ deployment: request.deploymentId === current.id ? current : previous, activity });
				await end.response;
			},
		})
		.on(BuildService, {
			getBuild: () => ({
				build: {
					id: "build-1",
					resourceId: resource.id,
					originEnvironmentId: "env-1",
					status: BuildStatus.SUCCEEDED,
					imageRepository: "registry.example.test/progress",
					imageDigest: `sha256:${"2".repeat(64)}`,
					startedAt: timestampFromMs(Date.now() - 120000),
					finishedAt: timestampFromMs(Date.now() - 52000),
				},
			}),
			listBuilds: () => ({}),
		})
		.on(ObservabilityService, {
			queryLogs: (request) => {
				const older = request.endTime !== undefined && Number(request.endTime.seconds) * 1000 < at;
				return {
					entries: [
						{
							timestamp: timestampFromMs(at + (older ? -1000 : 1000)),
							level: LogLevel.ERROR,
							body: older ? "Before failure" : "After failure",
						},
					],
				};
			},
			async *tailLogs() {},
		});
	return { api, resource, current, previous, activity };
}
export async function renderProgress(fixture = progressFixture(), search = "?env=production") {
	return { ...(await setup("resource", [1280, 900], fixture.api, search)), ...fixture };
}
