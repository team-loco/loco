import { clone, create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Route, Routes } from "react-router";
import { ConfigService } from "@gen/loco/config/v1/config_pb";
import {
	DeploymentSchema,
	DeploymentSpecSchema,
	ServiceDeploymentSpecSchema,
	ObservabilityConfigSchema,
	DeploymentService,
	DeploymentStatus,
	PlacementStatus,
} from "@gen/loco/deployment/v1/deployment_pb";
import { DomainService } from "@gen/loco/domain/v1/domain_pb";
import { EnvironmentSchema, EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { ResourceSchema, ResourceService, ResourceType, RegionAvailability } from "@gen/loco/resource/v1/resource_pb";
import { SecretService } from "@gen/loco/secret/v1/secret_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { Dashboard } from "@/pages/Dashboard";
import { Resources } from "@/pages/Resources";
import { Resource } from "@/pages/Resource";
import { Observability } from "@/pages/Observability";
import { draftsKey, type Draft } from "@/lib/drafts";
import { FakeApi, renderConsole } from "../fixture";

export const ORG = "org-1";
export const WORKSPACE = "ws-1";
export const REGION = "us-ca-1";
export const EAST = "us-va-1";
export const OFFLINE = "eu-north-1";
export const DOMAIN = "apps.example.test";
export const IMAGE = "registry.example.com/acme/shop:1";
export const PINNED = `${IMAGE}@sha256:${"a".repeat(64)}`;
export const env = create(EnvironmentSchema, {
	id: "env-1",
	workspaceId: WORKSPACE,
	slug: "production",
	name: "Production",
});
export const key = draftsKey(ORG, WORKSPACE, env.id);
export const base = `/org/${ORG}/wks/${WORKSPACE}`;
export const config = {
	defaultRegion: REGION,
	serviceDefaults: {
		observability: { injectOtel: true },
		cpu: "0.25",
		memory: "256Mi",
		minReplicas: 1,
		maxReplicas: 1,
		cpuTarget: 70,
		healthCheck: { path: "/healthz", intervalSeconds: 15, timeoutSeconds: 4, failureThreshold: 3 },
	},
	sizeLimits: {
		minCpuMillis: 100,
		maxCpuMillis: 2000,
		minMemoryBytes: 128n * 1024n * 1024n,
		maxMemoryBytes: 4096n * 1024n * 1024n,
		minReplicas: 1,
		maxReplicas: 4,
	},
	historyRetention: { events: { seconds: 604800n } },
};
export const regionInventory = [
	{ region: REGION, availability: RegionAvailability.AVAILABLE, healthStatus: "healthy" },
	{ region: EAST, availability: RegionAvailability.AVAILABLE, healthStatus: "degraded" },
	{ region: OFFLINE, availability: RegionAvailability.OFFLINE, healthStatus: "unhealthy" },
];
export function draft(edits: Draft["edits"] = {}): Draft {
	return { id: "draft-1", image: IMAGE, name: "shop", slug: "shop", createdMs: 0, edits };
}

/** Synthetic responses, including rollout snapshots; they do not prove backend persistence. */
export function serviceFixture() {
	const resource = create(ResourceSchema, {
		id: "res-1",
		workspaceId: WORKSPACE,
		name: "shop",
		slug: "shop",
		type: ResourceType.SERVICE,
	});
	const state = { resources: [] as (typeof resource)[], deployment: create(DeploymentSchema), failed: false };
	const api = new FakeApi();
	const stream = api.hold<never>();
	api
		.on(TokenService, { getScopes: () => ({ scopes: [{ scope: Scope.ADMIN, entityType: EntityType.SYSTEM }] }) })
		.on(ConfigService, { getConfig: () => config })
		.on(ResourceService, {
			listRegions: () => ({ regions: regionInventory }),
			listWorkspaceResources: () => ({ resources: state.resources, totalCount: state.resources.length }),
			createResource: () => {
				state.resources = [resource];
				return { resourceId: resource.id };
			},
			deleteResource: () => {
				state.resources = [];
				return {};
			},
			getResource: () => ({ resource }),
			getResourceEnv: () => ({}),
			getEnvironmentAllocation: () => ({}),
			listResourceOutputs: () => ({}),
		})
		.on(DomainService, {
			listAppDomains: () => ({ appDomains: [{ domain: DOMAIN, regions: [REGION] }] }),
			checkDomainAvailability: () => ({ isAvailable: true }),
			createResourceDomain: () => ({}),
		})
		.on(DeploymentService, {
			resolveImage: () => ({ image: PINNED }),
			createDeployment: (request) => {
				const status = state.failed ? PlacementStatus.FAILED : PlacementStatus.DEPLOYING;
				const requested = request.spec?.spec;
				if (requested?.case !== "service") throw new Error("Expected a service deployment");
				const service = clone(ServiceDeploymentSpecSchema, requested.value);
				service.observability = create(ObservabilityConfigSchema, { injectOtel: true });
				const spec = create(DeploymentSpecSchema, { spec: { case: "service", value: service } });
				state.deployment = create(DeploymentSchema, {
					id: "dep-created",
					resourceId: resource.id,
					environmentId: env.id,
					status: state.failed ? DeploymentStatus.FAILED : DeploymentStatus.DEPLOYING,
					createdAt: timestampFromMs(Date.now()),
					updatedAt: timestampFromMs(Date.now()),
					spec,
					specVersion: 1,
					placements: request.regions.map((region) => ({
						region,
						status,
						live: true,
						desiredReplicas: 2,
						currentRevision: 1n,
						problem: state.failed
							? {
									reason: "image_pull_failed",
									message: "Image could not be pulled",
									detail: "ImagePullBackOff: manifest unknown",
									replicaName: "service-new-1",
									logsQuery: "@replica:service-new-1",
								}
							: undefined,
						replicas: [
							{
								name: "service-new-1",
								uid: "replica-1",
								node: "worker-east-1",
								placementRevision: 1n,
								deploymentId: "dep-created",
								state: state.failed ? "Failing" : "Starting",
								detail: state.failed ? "ImagePullBackOff: manifest unknown" : "Waiting for readiness",
							},
						],
					})),
				});
				return { deploymentId: state.deployment.id };
			},
			listDeployments: () => ({ deployments: state.deployment.id === "" ? [] : [state.deployment] }),
			getDeployment: () => ({ deployment: state.deployment }),
			queryDeploymentBuckets: () => ({}),
			async *watchDeployment() {
				yield await Promise.resolve({ deployment: state.deployment });
				await stream.response;
			},
		})
		.on(UserService, { whoAmI: () => ({ user: { id: "user-1", name: "Owner" } }) })
		.on(OrgService, {
			listUserOrgs: () => ({ orgs: [{ id: ORG, name: "acme" }] }),
			getOrgLimits: () => ({}),
			listOrgMembers: () => ({}),
		})
		.on(WorkspaceService, {
			getWorkspace: () => ({
				workspace: {
					id: WORKSPACE,
					orgId: ORG,
					name: "shared",
					effectiveRetention: { logDays: 7, metricDays: 7, traceDays: 7 },
				},
			}),
			listOrgWorkspaces: () => ({ workspaces: [{ id: WORKSPACE, orgId: ORG, name: "shared" }] }),
		})
		.on(EnvironmentService, { listEnvironments: () => ({ environments: [env] }) })
		.on(SecretService, { listSecrets: () => ({}) })
		.on(EventService, { listEvents: () => ({}), async *streamEvents() {} })
		.on(ObservabilityService, {
			queryMetrics: () => ({}),
			queryLogs: () => ({}),
			queryLogBuckets: () => ({}),
			queryTraceBuckets: () => ({}),
			listTraces: () => ({}),
		});
	return { api, state };
}
export async function renderService(
	fixture = serviceFixture(),
	saved?: Draft,
	route = `${base}/resources?env=production&new=1`,
) {
	if (saved !== undefined) {
		localStorage.setItem(key, JSON.stringify([saved]));
		route = `${base}/resources?env=production&draft=${saved.id}`;
	}
	return {
		...(await renderConsole(
			<Routes>
				<Route index element={<Dashboard />} />
				<Route path="resources" element={<Resources />} />
				<Route path="resource/:resourceId" element={<Resource />} />
				<Route path="observability" element={<Observability />} />
			</Routes>,
			{ api: fixture.api, route, path: "/org/:orgId/wks/:workspaceId/*" },
		)),
		...fixture,
	};
}
