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
import { DomainService } from "@gen/loco/domain/v1/domain_pb";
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
	const [settings, setSettings] = useState(true);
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
			{settings ? (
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
						onBack={() => {
							setSettings(false);
						}}
						onDelete={() => undefined}
						onSaved={setNotice}
						saving={saving}
						onSave={async (next, validate) => {
							await save({ resource, environmentId: "env-1", regions, base, draft: next, validate });
						}}
					/>
				</SettingsSaveErrorsContext>
			) : (
				<button
					onClick={() => {
						setSettings(true);
					}}
				>
					Resource settings
				</button>
			)}
		</>
	);
}

export async function renderSettings(fixture = settingsFixture()) {
	await renderApp(<SettingsPage fixture={fixture} />, { api: fixture.api });
	return fixture;
}
