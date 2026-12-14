import { Code, ConnectError, createClient } from "@connectrpc/connect";
import { useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import type { DefaultServiceConfig } from "@gen/loco/config/v1/config_pb";
import { BuildService } from "@gen/loco/build/v1/build_pb";
import { DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { GitHubService } from "@gen/loco/github/v1/github_pb";
import { DomainSource } from "@gen/loco/domain/v1/domain_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { ResourceService, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { DOMAIN_AVAILABILITY_KEY } from "@/hooks/useDomainAvailability";
import { resolveDraftImage } from "@/hooks/useImageCheck";
import { invalidateDeploys } from "@/hooks/workspace-deployments";
import { getErrorMessage } from "@/lib/error-handler";
import {
	BUILD_OUTPUT_TYPE,
	EMPTY_PROGRESS,
	sourceFields,
	type SourceForm,
	type SourceProgress,
} from "@/lib/github-source";
import {
	apiFieldError,
	commandEntries,
	envVars,
	healthCheckSpec,
	scalingSpec,
	type ApiFieldError,
	type NewResourceForm,
} from "@/lib/new-resource";

export interface DeployError {
	message: string;
	field: ApiFieldError | null;
}

function sizing(form: NewResourceForm, defaults: DefaultServiceConfig) {
	const port = form.port.trim() === "" ? undefined : Number(form.port);
	const replicas = { cpu: form.cpu.trim(), memory: form.memory.trim(), ...scalingSpec(form) };
	const healthCheck = healthCheckSpec(form.health, defaults.healthCheck?.initialDelaySeconds ?? 0);
	return { port, replicas, health: healthCheck === undefined ? {} : { healthCheck } };
}

type Sizing = ReturnType<typeof sizing>;

function resourceRequest(
	workspaceId: string,
	env: Environment,
	form: NewResourceForm,
	{ port, replicas, health }: Sizing,
) {
	return {
		workspaceId,
		environmentId: env.id,
		name: form.name,
		type: ResourceType.SERVICE,
		...(form.description.trim() === "" ? {} : { description: form.description.trim() }),
		...(form.isPublic
			? {
					domain: {
						domainSource: DomainSource.APP,
						subdomain: form.subdomain,
						appDomain: form.appDomain,
					},
				}
			: {}),
		spec: {
			spec: {
				case: "service" as const,
				value: {
					routing: { port },
					regions: Object.fromEntries(form.regions.map((r) => [r, { enabled: true, ...replicas }])),
					...health,
				},
			},
		},
	};
}

function deploymentRequest(
	resourceId: string,
	env: Environment,
	form: NewResourceForm,
	{ port, replicas, health }: Sizing,
	build: { type: string; image?: string; buildId?: string },
) {
	return {
		resourceId,
		regions: form.regions,
		environmentId: env.id,
		spec: {
			spec: {
				case: "service" as const,
				value: {
					build,
					regions: Object.fromEntries(form.regions.map((r) => [r, replicas])),
					env: Object.fromEntries(envVars(form.vars)),
					port,
					command: commandEntries(form.command),
					args: commandEntries(form.args),
					...health,
				},
			},
		},
	};
}

const RESUMED_TEXT = "An earlier attempt created this service. Deploy again to finish it.";

/**
 * Creates a service and deploys it. A service from a repository can carry on after steps an earlier
 * attempt finished: `resumed` is what a draft saved of them, and `onProgress` saves each attempt's.
 */
export function useServiceDeploy(
	workspaceId: string,
	env: Environment,
	{
		resumed,
		onProgress,
	}: { resumed?: SourceProgress | undefined; onProgress?: ((progress: SourceProgress) => void) | undefined } = {},
) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const [isPending, setIsPending] = useState(false);
	const [continuing, setContinuing] = useState(false);
	const [retainedResourceId, setRetainedResourceId] = useState<string | undefined>(resumed?.resourceId);
	const [deployError, setDeployError] = useState<DeployError | null>(
		resumed?.resourceId === undefined ? null : { message: RESUMED_TEXT, field: null },
	);
	const [progress, setProgress] = useState<SourceProgress>({ ...EMPTY_PROGRESS, ...resumed });

	const removed = async (resourceId: string) => {
		try {
			await createClient(ResourceService, transport).deleteResource({ resourceId });
			return true;
		} catch {
			return false;
		}
	};

	const attempt = async (
		form: NewResourceForm,
		defaults: DefaultServiceConfig,
	): Promise<{ error: DeployError | null; resourceId: string | undefined }> => {
		const size = sizing(form, defaults);
		try {
			const deployments = createClient(DeploymentService, transport);
			const { image } = await resolveDraftImage(queryClient, transport, workspaceId, form.image);
			const { resourceId } = await createClient(ResourceService, transport).createResource(
				resourceRequest(workspaceId, env, form, size),
			);
			const result = await (async (): Promise<{ error: string | null; cause: unknown }> => {
				try {
					await deployments.createDeployment(deploymentRequest(resourceId, env, form, size, { type: "image", image }));
					return { error: null, cause: null };
				} catch (err) {
					return { error: getErrorMessage(err, "Couldn't start the deployment"), cause: err };
				}
			})();
			const regions = form.regions.map((region) => ({ region, ...result }));
			const failures = regions.filter((r) => r.error !== null);
			const first = failures[0];
			if (
				first !== undefined &&
				first.error !== null &&
				failures.length === regions.length &&
				(await removed(resourceId))
			) {
				return {
					error: { message: `Couldn't deploy ${form.image.trim()}: ${first.error}`, field: apiFieldError(first.cause) },
					resourceId: undefined,
				};
			}
			if (first !== undefined) {
				return {
					error: {
						message: regions.length === 1 ? first.error! : failures.map((r) => `${r.region}: ${r.error}`).join(", "),
						field: apiFieldError(first.cause),
					},
					resourceId,
				};
			}
			return { error: null, resourceId };
		} catch (err) {
			const error = { message: getErrorMessage(err, "Couldn't create the resource"), field: apiFieldError(err) };
			return { error, resourceId: undefined };
		}
	};

	// A service from a repository is created, given its source, built and deployed in turn. Once it has a
	// build nothing is deleted: a failure leaves the service, source and build logs, and a retry carries on.
	const attemptSource = async (
		form: NewResourceForm,
		defaults: DefaultServiceConfig,
		source: SourceForm,
		done: SourceProgress,
	): Promise<{ error: DeployError | null; resourceId: string | undefined }> => {
		const size = sizing(form, defaults);
		let step = "create the service";
		// Each finished step is kept at once, so a reload after it carries on from there.
		const record = () => {
			setProgress({ ...done });
			onProgress?.({ ...done });
		};
		try {
			if (done.resourceId === undefined) {
				const created = await createClient(ResourceService, transport).createResource(
					resourceRequest(workspaceId, env, form, size),
				);
				done.resourceId = created.resourceId;
				record();
			}
			const resourceId = done.resourceId;
			if (!done.sourceSaved) {
				step = "save the repository";
				const github = createClient(GitHubService, transport);
				let loaded;
				try {
					loaded = await github.getSource({ resourceId, environmentId: env.id });
				} catch (err) {
					if (!(err instanceof ConnectError) || err.code !== Code.NotFound) throw err;
					// The service of an earlier attempt was deleted meanwhile; the next attempt creates it again.
					Object.assign(done, EMPTY_PROGRESS);
					record();
					throw new Error("The service from the earlier attempt no longer exists. Deploy again to create it.", {
						cause: err,
					});
				}
				await github.setSource({
					resourceId,
					environmentId: env.id,
					revision: loaded.revision,
					...sourceFields(source),
				});
				done.sourceSaved = true;
				record();
			}
			if (done.buildId === undefined) {
				step = "start the build";
				const { build } = await createClient(BuildService, transport).createGitHubBuild({
					resourceId,
					environmentId: env.id,
				});
				if (build === undefined) throw new Error("The API returned no build");
				done.buildId = build.id;
				record();
			}
			step = "create the deployment";
			await createClient(DeploymentService, transport).createDeployment(
				deploymentRequest(resourceId, env, form, size, { type: BUILD_OUTPUT_TYPE, buildId: done.buildId }),
			);
			return { error: null, resourceId };
		} catch (err) {
			const reason = getErrorMessage(err, "Failed");
			const message =
				done.buildId === undefined
					? `Couldn't ${step}: ${reason}`
					: `The build started, but Loco couldn't ${step}: ${reason}`;
			return { error: { message, field: apiFieldError(err) }, resourceId: done.resourceId };
		}
	};

	const deploy = async (form: NewResourceForm, defaults: DefaultServiceConfig) => {
		setDeployError(null);
		setIsPending(true);
		setContinuing(progress.resourceId !== undefined);
		const done = { ...progress };
		const result =
			form.source === undefined
				? await attempt(form, defaults)
				: await attemptSource(form, defaults, form.source, done);
		setRetainedResourceId(result.resourceId);
		if (form.source !== undefined) {
			const next = result.error === null ? EMPTY_PROGRESS : done;
			setProgress(next);
			onProgress?.(next);
		}
		setIsPending(false);
		setDeployError(result.error);
		void invalidateDeploys(queryClient, transport, workspaceId, result.resourceId);
		void queryClient.invalidateQueries({ queryKey: [DOMAIN_AVAILABILITY_KEY] });
		return result;
	};

	return {
		isPending,
		resourceId: retainedResourceId,
		/** The service exists from an attempt, so its fields and address no longer change. */
		created: progress.resourceId !== undefined,
		/** The next or running attempt continues one that created the service; its button reads Retry deployment. */
		retrying: progress.resourceId !== undefined && (isPending ? continuing : true),
		/** The repository is saved for the service; changing the form no longer changes what a retry builds. */
		sourceLocked: progress.sourceSaved,
		deployError,
		deploy,
		clearError: () => {
			if (retainedResourceId === undefined) setDeployError(null);
		},
	};
}
