import { expect } from "vitest";
import { Route, Routes } from "react-router";
import { OrgService } from "@gen/loco/org/v1/org_pb";
import { page } from "vitest/browser";
import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import { EnvironmentKind, EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { GitHubService } from "@gen/loco/github/v1/github_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { SecretService } from "@gen/loco/secret/v1/secret_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { DomainService } from "@gen/loco/domain/v1/domain_pb";
import { CommandPaletteProvider } from "@/components/shell/CommandMenu";
import { AuthProvider } from "@/auth/AuthProvider";
import { Toaster } from "@/components/design/Sonner";
import { ThemeProvider } from "@/lib/ThemeProvider";
import { KeyboardShortcutsProvider } from "@/components/shell/KeyboardShortcuts";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { ContextProvider } from "@/context/ContextProvider";
import { Resource } from "@/pages/Resource";
import { ConfigService, DefaultServiceConfigSchema } from "@gen/loco/config/v1/config_pb";
import {
	DeploymentSchema,
	DeploymentService,
	DeploymentStatus,
	FailurePolicySchema,
	RestartPolicy,
	HealthCheckConfigSchema,
	type ServiceDeploymentSpec,
} from "@gen/loco/deployment/v1/deployment_pb";
import { ResourceSchema, ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { FakeApi, openGroup, renderApp, renderConsole } from "../fixture";

export const WEST = "us-ca-1";
export const EAST = "us-va-1";
export const DIGEST = `sha256:${"a".repeat(64)}`;
export const CHECK = create(HealthCheckConfigSchema, {
	path: "/server",
	initialDelaySeconds: 5,
	intervalSeconds: 30,
	timeoutSeconds: 5,
	failureThreshold: 3,
});
const POLICY = create(FailurePolicySchema, {
	restartPolicy: RestartPolicy.ON_FAILURE,
	maxRestarts: 5,
	deployTimeoutSeconds: 300,
});
export const DEFAULTS = create(DefaultServiceConfigSchema, {
	cpu: "100m",
	memory: "128Mi",
	minReplicas: 1,
	maxReplicas: 1,
	cpuTarget: 70,
	observability: { injectOtel: true, traceSampling: 100 },
	healthCheck: { ...CHECK, path: "/healthz", initialDelaySeconds: 17 },
});

/** Stateful fake snapshots, not evidence of API persistence or a real rollout. */
export function settingsFixture({
	health = true,
	regions = [WEST],
	deployed = true,
	publicAccess = false,
	command = false,
}: { health?: boolean; regions?: string[]; deployed?: boolean; publicAccess?: boolean; command?: boolean } = {}) {
	const resource = create(ResourceSchema, {
		id: "res-1",
		workspaceId: "ws-1",
		slug: "web",
		name: "Public Shop",
		domains: publicAccess ? [{ id: "dom-1", environmentId: "env-1", domain: "web.apps.example.test" }] : [],
		environments: [
			{
				environmentId: "env-1",
				failurePolicy: POLICY,
				spec: {
					spec: { case: "service", value: { routing: { port: 8080 }, healthCheck: health ? CHECK : undefined } },
				},
			},
		],
	});
	const state = {
		resource,
		deployments: deployed
			? regions.map((region) =>
					create(DeploymentSchema, {
						id: `dep-${region}`,
						resourceId: resource.id,
						environmentId: "env-1",
						status: DeploymentStatus.RUNNING,
						placements: [{ region, live: true }],
						spec: {
							spec: {
								case: "service",
								value: {
									build: {
										type: "image",
										image: `registry.example.com/echo:1@${DIGEST}`,
										entrypoint: ["/stored/start"],
										cmd: ["--name=hello world", "--port=8080"],
									},
									regions: { [region]: { cpu: "100m", memory: "128Mi", minReplicas: 1, maxReplicas: 1 } },
									port: 8080,
									observability: { injectOtel: true, traceSampling: 100 },
									healthCheck: health ? CHECK : undefined,
									args: command ? ["-text=old"] : [],
									env: { LOG_LEVEL: "info" },
								},
							},
						},
					}),
				)
			: [],
		failing: new Set<string>(),
		override: {} as Partial<ServiceDeploymentSpec>,
	};
	const api: FakeApi = new FakeApi()
		.on(SecretService, { listSecrets: () => ({ secrets: [] }) })
		.on(ObservabilityService, { queryMetrics: () => ({}) })
		.on(ConfigService, {
			getConfig: () => ({
				serviceDefaults: DEFAULTS,
				sizeLimits: {
					minReplicas: 1,
					maxReplicas: 10,
					minCpuMillis: 100,
					maxCpuMillis: 4000,
					minMemoryBytes: 134217728n,
					maxMemoryBytes: 8589934592n,
				},
			}),
		})
		.on(SecretService, { listSecrets: () => ({ secrets: [] }) })
		.on(GitHubService, { getSource: () => ({ revision: 1n }), listInstallations: () => ({ configured: true }) })
		.on(ResourceService, {
			getResource: (request) => {
				if (request.key.case === "slugKey" && request.key.value.slug !== state.resource.slug)
					throw new ConnectError("resource not found", Code.NotFound);
				return { resource: state.resource };
			},
			listWorkspaceResources: () => ({ resources: [state.resource] }),
			getResourceEnv: () => ({ env: { LOG_LEVEL: "info" } }),
			listResourceOutputs: () => ({ resources: [] }),
			listRegions: () => ({ regions: [] }),
		})
		.on(DomainService, {
			deleteResourceDomain: () => {
				state.resource.domains = [];
				return {};
			},
		})
		.on(DeploymentService, {
			listDeployments: () => ({ deployments: state.deployments }),
			resolveImage: ({ image }) => {
				if (image.endsWith(":3")) return { image: `${image}@${DIGEST}` };
				if (image.endsWith(":4")) return { image: `${image}@${DIGEST}`, cmd: ["--serve"] };
				return {
					image: `${image}@${DIGEST}`,
					entrypoint: ["/edited/start"],
					cmd: ["--name=hello world", "--port=8080"],
				};
			},
			createDeployment: (request) => {
				if (request.regions.some((region) => state.failing.has(region)))
					throw new ConnectError("region down", Code.Unavailable);
				const snapshot = create(DeploymentSchema, {
					id: `saved-${api.requests(DeploymentService, "createDeployment").length}`,
					resourceId: resource.id,
					environmentId: "env-1",
					spec: request.spec,
					placements: request.regions.map((region) => ({ region, live: true })),
					status: DeploymentStatus.RUNNING,
				});
				if (snapshot.spec?.spec.case === "service") {
					const service = snapshot.spec.spec.value;
					Object.assign(service, state.override);
					if (service.build !== undefined) {
						if (!service.build.image.includes("@")) service.build.image += `@${DIGEST}`;
						service.build.entrypoint = ["/edited/start"];
						service.build.cmd = ["--name=hello world", "--port=8080"];
					}
				}
				state.deployments = [
					...state.deployments.filter((d) => !d.placements.some((p) => request.regions.includes(p.region))),
					snapshot,
				];
				if (request.removeHealthCheck) {
					const stored = state.resource.environments[0]?.spec?.spec;
					if (stored?.case === "service") stored.value.healthCheck = undefined;
				}
				return { deploymentId: snapshot.id };
			},
		});
	return { api, state };
}

export type SettingsFixture = ReturnType<typeof settingsFixture>;

/** Opens the settings of the fixture's resource on one group; each group shows only its own rows. */
export async function renderSettings(fixture = settingsFixture(), group = "source") {
	await renderResource(fixture, { group });
	return fixture;
}

const SETTINGS_ROUTE = "/org/org-1/wks/ws-1/resource/res-1?env=production&tab=settings";

export async function renderResource(
	fixture: SettingsFixture,
	{
		group = "source",
		route = `${SETTINGS_ROUTE}&group=${group}`,
		shell = false,
		scope = Scope.ADMIN,
		environments = [{ id: "env-1", workspaceId: "ws-1", slug: "production", name: "Production" }],
		scopes = [{ entityType: EntityType.SYSTEM, scope }],
	}: {
		group?: string;
		route?: string;
		shell?: boolean;
		scope?: Scope;
		environments?: { id: string; workspaceId: string; slug: string; name: string; kind?: EnvironmentKind }[];
		scopes?: { entityType: EntityType; entityId?: string; scope: Scope }[];
	} = {},
) {
	fixture.api
		.on(OrgService, { listUserOrgs: () => ({ orgs: [{ id: "org-1", name: "Acme" }] }) })
		.on(UserService, { whoAmI: () => ({ user: { id: "user-1", email: "tester@example.test" } }) })
		.on(WorkspaceService, {
			getWorkspace: () => ({ workspace: { id: "ws-1", orgId: "org-1", name: "Shared", slug: "shared" } }),
		})
		.on(TokenService, { getScopes: () => ({ scopes }) })
		.on(EnvironmentService, {
			listEnvironments: () => ({ environments }),
		})
		.on(ResourceService, {
			queryJobActivity: () => ({}),
		})
		.on(DomainService, { listAppDomains: () => ({ appDomains: [] }) })
		.on(EventService, { listEvents: () => ({ events: [] }) })
		.on(DeploymentService, { queryDeploymentBuckets: () => ({ buckets: [] }) });
	if (shell)
		return await renderConsole(
			<Routes>
				<Route path="resource/:resourceId" element={<Resource />} />
				<Route index element={<h1>Dashboard destination</h1>} />
			</Routes>,
			{ api: fixture.api, route, path: "/org/:orgId/wks/:workspaceId/*" },
		);
	return await renderApp(
		<AuthProvider>
			<ThemeProvider>
				<Toaster />
				<ContextProvider>
					<KeyboardShortcutsProvider>
						<CommandPaletteProvider>
							<Resource />
						</CommandPaletteProvider>
					</KeyboardShortcutsProvider>
				</ContextProvider>
			</ThemeProvider>
		</AuthProvider>,
		{
			api: fixture.api,
			route,
			path: "/org/:orgId/wks/:workspaceId/resource/:resourceId",
		},
	);
}

export const field = (name: string) => page.getByRole("textbox", { name, exact: true });
export const shown = (group: string) => page.getByRole("group", { name: group, exact: true });
export const addTo = (group: string) => shown(group).getByRole("button", { name: "Add" });
export const discard = () => page.getByRole("button", { name: "Discard", exact: true });
export const save = () => page.getByRole("button", { name: "Save & redeploy", exact: true });
export async function saveAndWait() {
	await save().click();
	await expect.element(discard()).not.toBeInTheDocument();
}

export { openGroup };
