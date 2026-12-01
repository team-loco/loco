import { EnvironmentService } from "@gen/loco/environment/v1/environment_pb";
import { EventService } from "@gen/loco/event/v1/event_pb";
import { ObservabilityService } from "@gen/loco/observability/v1/observability_pb";
import { SecretService } from "@gen/loco/secret/v1/secret_pb";
import { EntityType, Scope, TokenService } from "@gen/loco/token/v1/token_pb";
import { DomainService } from "@gen/loco/domain/v1/domain_pb";
import { CommandPaletteProvider } from "@/components/shell/CommandMenu";
import { AuthProvider } from "@/auth/AuthProvider";
import { ThemeProvider } from "@/lib/ThemeProvider";
import { KeyboardShortcutsProvider } from "@/components/shell/KeyboardShortcuts";
import { UserService } from "@gen/loco/user/v1/user_pb";
import { WorkspaceService } from "@gen/loco/workspace/v1/workspace_pb";
import { ContextProvider } from "@/context/ContextProvider";
import { Resource } from "@/pages/Resource";
import { clone, create } from "@bufbuild/protobuf";
import { Code, ConnectError, createClient } from "@connectrpc/connect";
import { useTransport } from "@connectrpc/connect-query";
import { useState } from "react";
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
import { Notice } from "@/components/design/Notice";
import { buildRegions, type Notice as NoticeState } from "@/pages/resource/model";
import { baseline, type SettingsDraft } from "@/pages/resource/settings-draft";
import { SettingsSaveErrorsContext } from "@/pages/resource/SettingsSections";
import { SettingsView } from "@/pages/resource/SettingsView";
import { useSaveSettings } from "@/pages/resource/useSaveSettings";
import { FakeApi, renderApp } from "../fixture";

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
	observability: { injectOtel: true },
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
									observability: { injectOtel: true },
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
		.on(ResourceService, {
			getResource: () => ({ resource: state.resource }),
			getResourceEnv: () => ({ env: { LOG_LEVEL: "info" } }),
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

function SettingsPage({ fixture }: { fixture: SettingsFixture }) {
	const { state } = fixture;
	const transport = useTransport();
	const [resource, setResource] = useState(() => clone(ResourceSchema, state.resource));
	const [deployments, setDeployments] = useState(() => state.deployments.map((d) => clone(DeploymentSchema, d)));
	const [draft, setDraft] = useState<SettingsDraft>({});
	const [notice, setNotice] = useState<NoticeState | null>(null);
	const { save, saving, saveErrors } = useSaveSettings(async (next, saved) => {
		setNotice(saved);
		const response = await createClient(ResourceService, transport).getResource({
			key: { case: "resourceId", value: resource.id },
		});
		const history = await createClient(DeploymentService, transport).listDeployments({
			resourceId: resource.id,
			environmentId: "env-1",
		});
		if (response.resource === undefined) throw new Error("Missing resource snapshot");
		setResource(response.resource);
		setDeployments(history.deployments);
		setDraft(next);
	});
	const regions = buildRegions(resource, deployments, "env-1", undefined);
	const stored = resource.environments[0]?.spec?.spec;
	const base = baseline(
		resource.slug,
		resource.name,
		resource.description ?? "",
		regions,
		[],
		resource.domains.length > 0,
		DEFAULTS,
		resource.environments[0]?.failurePolicy,
		stored?.case === "service" ? stored.value.healthCheck : undefined,
	);
	return (
		<>
			{notice !== null && (
				<Notice role="status" tone={notice.tone} title={notice.title}>
					{notice.message}
				</Notice>
			)}
			<SettingsSaveErrorsContext value={saveErrors}>
				<SettingsView
					resource={resource}
					secretsNotice={null}
					environmentId="env-1"
					regions={regions}
					draft={draft}
					base={base}
					focus="settings"
					canWrite
					canDelete
					canReadWorkspace={false}
					onDraft={setDraft}
					onBack={() => undefined}
					onDelete={() => undefined}
					onSaved={setNotice}
					saving={saving}
					onSave={async (next, validate) => {
						await save({ resource, environmentId: "env-1", regions, base, draft: next, validate });
					}}
				/>
			</SettingsSaveErrorsContext>
		</>
	);
}

export async function renderSettings(fixture = settingsFixture()) {
	await renderApp(<SettingsPage fixture={fixture} />, { api: fixture.api });
	return fixture;
}

export async function renderResource(fixture: SettingsFixture) {
	fixture.api
		.on(UserService, { whoAmI: () => ({ user: { id: "user-1", email: "tester@example.test" } }) })
		.on(WorkspaceService, {
			getWorkspace: () => ({ workspace: { id: "ws-1", orgId: "org-1", name: "Shared", slug: "shared" } }),
		})
		.on(TokenService, { getScopes: () => ({ scopes: [{ entityType: EntityType.SYSTEM, scope: Scope.ADMIN }] }) })
		.on(EnvironmentService, {
			listEnvironments: () => ({
				environments: [{ id: "env-1", workspaceId: "ws-1", slug: "production", name: "Production" }],
			}),
		})
		.on(ResourceService, {
			listWorkspaceResources: () => ({ resources: [fixture.state.resource] }),
			listResourceOutputs: () => ({ resources: [] }),
			queryCronActivity: () => ({}),
		})
		.on(DomainService, { listAppDomains: () => ({ appDomains: [] }) })
		.on(SecretService, { listSecrets: () => ({ secrets: [] }) })
		.on(EventService, { listEvents: () => ({ events: [] }) })
		.on(ObservabilityService, { queryMetrics: () => ({}) })
		.on(DeploymentService, { queryDeploymentBuckets: () => ({ buckets: [] }) });
	return await renderApp(
		<AuthProvider>
			<ThemeProvider>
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
			route: "/org/org-1/wks/ws-1/resource/res-1?env=production&tab=settings",
			path: "/org/:orgId/wks/:workspaceId/resource/:resourceId",
		},
	);
}
