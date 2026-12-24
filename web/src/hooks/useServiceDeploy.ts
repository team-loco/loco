import { create, fromJson, toJson } from "@bufbuild/protobuf";
import { Code, ConnectError, createClient } from "@connectrpc/connect";
import { useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import type { DefaultServiceConfig } from "@gen/loco/config/v1/config_pb";
import { BuildService } from "@gen/loco/build/v1/build_pb";
import { CreateDeploymentRequestSchema, DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { GitHubService } from "@gen/loco/github/v1/github_pb";
import { DomainSource } from "@gen/loco/domain/v1/domain_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { ResourceService, ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { DOMAIN_AVAILABILITY_KEY } from "@/hooks/useDomainAvailability";
import { resolveDraftImage } from "@/hooks/useImageCheck";
import { invalidateDeploys } from "@/hooks/workspace-deployments";
import { getErrorMessage, serverAnswered } from "@/lib/error-handler";
import { configuredRegions, resourceConfiguration } from "@/lib/resource-regions";
import { settleFailedDeploy, unconfirmedDeployText } from "@/lib/first-deploy";
import {
	BUILD_OUTPUT_TYPE,
	EMPTY_PROGRESS,
	sourceFields,
	type SourceForm,
	type SourceProgress,
} from "@/lib/github-source";
import {
	apiFieldError,
	envVars,
	healthCheckSpec,
	scalingSpec,
	type ApiFieldError,
	type NewResourceForm,
} from "@/lib/new-resource";

export interface DeployError {
	message: string;
	field: ApiFieldError | null;
	/** The attempt stopped while saving the repository, which is still editable. */
	atSource?: boolean;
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
	idempotencyKey: string,
) {
	return {
		resourceId,
		regions: form.regions,
		environmentId: env.id,
		idempotencyKey,
		spec: {
			spec: {
				case: "service" as const,
				value: {
					build,
					regions: Object.fromEntries(form.regions.map((r) => [r, replicas])),
					env: Object.fromEntries(envVars(form.vars)),
					port,
					command: form.command,
					args: form.args,
					...health,
				},
			},
		},
	};
}

function sameRegions(a: readonly string[], b: readonly string[]): boolean {
	return a.length === b.length && a.every((region) => b.includes(region));
}

const GONE_TEXT = "The service from the earlier attempt no longer exists. Deploy again to create it.";

function isNotFound(err: unknown): boolean {
	return err instanceof ConnectError && err.code === Code.NotFound;
}

class StorageError extends Error {
	constructor() {
		super("Couldn't save the deploy request in this browser; free up site storage and retry");
	}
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
		readProgress,
		lockName,
	}: {
		resumed?: SourceProgress | undefined;
		/** Saves the progress; false when it could not be stored. */
		onProgress?: ((progress: SourceProgress) => boolean) | undefined;
		/** The attempts of one draft run one at a time, across tabs, under this name. */
		lockName?: string | undefined;
		/** The progress saved now; another tab on the same draft may have moved it since this one loaded. */
		readProgress?: (() => SourceProgress | undefined) | undefined;
	} = {},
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

	const attempt = async (
		form: NewResourceForm,
		defaults: DefaultServiceConfig,
		portOpen: boolean,
	): Promise<{ error: DeployError | null; resourceId: string | undefined }> => {
		try {
			const deployments = createClient(DeploymentService, transport);
			const { image, port } = await resolveDraftImage(queryClient, transport, workspaceId, form.image);
			const size = sizing(portOpen && port > 0 ? { ...form, port: port.toString() } : form, defaults);
			const { resourceId } = await createClient(ResourceService, transport).createResource(
				resourceRequest(workspaceId, env, form, size),
			);
			try {
				await deployments.createDeployment(
					deploymentRequest(resourceId, env, form, size, { type: "image", image }, crypto.randomUUID()),
				);
			} catch (err) {
				const message = getErrorMessage(err, "Couldn't start the deployment");
				const field = apiFieldError(err);
				const outcome = await settleFailedDeploy(
					err,
					async () => await createClient(ResourceService, transport).deleteResource({ resourceId }),
				);
				if (outcome === "removed") {
					return {
						error: { message: `Couldn't deploy ${form.image.trim()}: ${message}`, field },
						resourceId: undefined,
					};
				}
				const text = outcome === "unconfirmed" ? `${message} ${unconfirmedDeployText("service")}` : message;
				return { error: { message: text, field }, resourceId };
			}
			return { error: null, resourceId };
		} catch (err) {
			const error = { message: getErrorMessage(err, "Couldn't create the resource"), field: apiFieldError(err) };
			return { error, resourceId: undefined };
		}
	};

	// Saves the form's regions when they differ from the ones the service stores in this environment. A
	// save whose reply was lost shows as equal on the next attempt, so it is never repeated.
	const saveRegions = async (resourceId: string, form: NewResourceForm, { replicas }: Sizing) => {
		const resources = createClient(ResourceService, transport);
		const { resource } = await resources.getResource({ key: { case: "resourceId", value: resourceId } });
		const configuration = resource === undefined ? undefined : resourceConfiguration(resource, env.id);
		if (resource === undefined || configuration === undefined) {
			throw new Error(`The service has no configuration in ${env.name}`);
		}
		if (sameRegions(configuredRegions(resource, env.id), form.regions)) return;
		await resources.updateResource({
			resourceId,
			environmentId: env.id,
			revision: configuration.revision,
			regions: { targets: Object.fromEntries(form.regions.map((r) => [r, { enabled: true, ...replicas }])) },
		});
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
			return onProgress?.({ ...done }) !== false;
		};
		// The service of an earlier attempt was deleted meanwhile; the next attempt creates it again.
		const gone = (cause: unknown) => {
			Object.assign(done, EMPTY_PROGRESS);
			record();
			return new Error(GONE_TEXT, { cause });
		};
		try {
			if (done.resourceId === undefined) {
				const created = await createClient(ResourceService, transport).createResource(
					resourceRequest(workspaceId, env, form, size),
				);
				done.resourceId = created.resourceId;
				done.regions = form.regions;
				done.port = form.port;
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
					if (!isNotFound(err)) throw err;
					throw gone(err);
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
				let build;
				try {
					({ build } = await createClient(BuildService, transport).createGitHubBuild({
						resourceId,
						environmentId: env.id,
					}));
				} catch (err) {
					throw isNotFound(err) ? gone(err) : err;
				}
				if (build === undefined) throw new Error("The API returned no build");
				done.buildId = build.id;
				record();
			}
			const deployments = createClient(DeploymentService, transport);
			// A request an earlier attempt sent is settled first, resent as it was with its idempotency key, so
			// a reply that was lost, defaults that changed or another tab never produce a second deployment.
			step = "create the deployment";
			if (done.pending !== undefined && !done.deployed) {
				try {
					await deployments.createDeployment(fromJson(CreateDeploymentRequestSchema, done.pending));
					done.deployed = true;
				} catch (err) {
					// Only a lost reply leaves it unknown whether the deployment exists; any answer means it does not.
					if (!serverAnswered(err)) throw err;
				}
				done.pending = undefined;
				record();
			}
			step = "save the regions";
			try {
				await saveRegions(resourceId, form, size);
			} catch (err) {
				throw isNotFound(err) ? gone(err) : err;
			}
			if (done.deployed) return { error: null, resourceId };
			step = "create the deployment";
			// Each request gets its own idempotency key. The server compares a key with the whole request, so a
			// request is never rebuilt under a key: the regions the user changed between attempts, or defaults
			// that changed since, would make it a different request.
			const request = create(
				CreateDeploymentRequestSchema,
				deploymentRequest(
					resourceId,
					env,
					form,
					size,
					{ type: BUILD_OUTPUT_TYPE, buildId: done.buildId },
					crypto.randomUUID(),
				),
			);
			done.pending = toJson(CreateDeploymentRequestSchema, request);
			// Nothing is sent unless the request is kept: a retry has to resend it as it was.
			if (!record()) throw new StorageError();
			await deployments.createDeployment(request);
			return { error: null, resourceId };
		} catch (err) {
			const reason = getErrorMessage(err, "Failed");
			const unconfirmed =
				step === "create the deployment" && !serverAnswered(err) ? ` ${unconfirmedDeployText("service")}` : "";
			const message =
				err instanceof StorageError
					? err.message
					: done.buildId === undefined
						? `Couldn't ${step}: ${reason}${unconfirmed}`
						: `The build started, but Loco couldn't ${step}: ${reason}${unconfirmed}`;
			return {
				error: { message, field: apiFieldError(err), atSource: step === "save the repository" },
				resourceId: done.resourceId,
			};
		}
	};

	// A second tab on the same draft waits for the first attempt to finish, then reads what it saved.
	const exclusive = async <T>(run: () => Promise<T>): Promise<T> =>
		lockName === undefined ? await run() : await navigator.locks.request(lockName, run);

	/** `portOpen` says nobody chose the port, so an image's own port applies even when the form could not read it. */
	const deploy = async (form: NewResourceForm, defaults: DefaultServiceConfig, portOpen: boolean) => {
		setDeployError(null);
		setIsPending(true);
		// The progress is saved before the lock is released, so the next tab reads this attempt's result.
		const result = await exclusive(async () => {
			const done = { ...(form.source === undefined ? progress : (readProgress?.() ?? progress)) };
			setContinuing(done.resourceId !== undefined);
			const finished =
				form.source === undefined
					? await attempt(form, defaults, portOpen)
					: await attemptSource(form, defaults, form.source, done);
			setRetainedResourceId(finished.resourceId);
			if (form.source !== undefined) {
				const next = finished.error === null ? EMPTY_PROGRESS : done;
				setProgress(next);
				onProgress?.(next);
			}
			return finished;
		});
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
