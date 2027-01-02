import { create, fromJson, toJson } from "@bufbuild/protobuf";
import { Code, ConnectError, createClient } from "@connectrpc/connect";
import { useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { BuildService } from "@gen/loco/build/v1/build_pb";
import { CreateDeploymentRequestSchema, DeploymentService } from "@gen/loco/deployment/v1/deployment_pb";
import { GitHubService } from "@gen/loco/github/v1/github_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { ResourceService } from "@gen/loco/resource/v1/resource_pb";
import { DOMAIN_AVAILABILITY_KEY } from "@/hooks/useDomainAvailability";
import { resolveDraftImage } from "@/hooks/useImageCheck";
import { invalidateDeploys } from "@/hooks/workspace-deployments";
import { countCreatedResource } from "@/hooks/workspace-resources";
import { createStorage } from "@/hooks/useStorageCreate";
import type { DeployPlan } from "@/lib/deploy-plan";
import type { DraftVolume, RetainedJob } from "@/lib/drafts";
import { getErrorMessage, serverAnswered } from "@/lib/error-handler";
import { configuredRegions, resourceConfiguration } from "@/lib/resource-regions";
import { leftText, settleFailedDeploy, unconfirmedDeployText, type DeployNoun } from "@/lib/first-deploy";
import {
	BUILD_OUTPUT_TYPE,
	EMPTY_PROGRESS,
	sourceFields,
	type SourceForm,
	type SourceProgress,
} from "@/lib/github-source";
import { isBuildDead } from "@/pages/resource/builds";
import { apiFieldError, type ApiField, type ApiFieldError } from "@/lib/new-resource";

export interface DeployError {
	message: string;
	field: ApiFieldError | null;
	/** The attempt stopped while saving the repository, which is still editable. */
	atSource?: boolean;
	/** What the attempt left behind. */
	note?: string;
}

interface Attempt {
	error: DeployError | null;
	resourceId: string | undefined;
}

const API_FIELD_LABEL: Record<ApiField, string> = {
	image: "Container image",
	port: "Port",
	path: "Health check path",
	interval: "Health check interval",
	timeout: "Health check timeout",
	failAfter: "Health check fail after",
	cpu: "CPU",
	memory: "Memory",
	replicas: "Replicas",
	command: "Command",
	args: "Arguments",
};

/** What a footer says about a failed deploy; an image problem shows under its own field. */
export function deployErrorText(error: DeployError | null): string | null {
	if (error === null) return null;
	const { field, message, note } = error;
	const withNote = (text: string) => (note === undefined ? text : `${text} ${note}`);
	if (field === null) return withNote(message);
	if (field.field === "image") return note ?? null;
	return withNote(`${API_FIELD_LABEL[field.field]}: ${field.message}`);
}

function sameRegions(a: readonly string[], b: readonly string[]): boolean {
	return a.length === b.length && a.every((region) => b.includes(region));
}

function isNotFound(err: unknown): boolean {
	return err instanceof ConnectError && err.code === Code.NotFound;
}

/** Codes the server can answer with after the deployment committed. */
const UNSETTLED_CODES = new Set([Code.Canceled, Code.Unknown, Code.DeadlineExceeded, Code.Internal, Code.Unavailable]);

/** The server's answer shows the deployment request created nothing. */
function createdNothing(err: unknown): boolean {
	return err instanceof ConnectError && serverAnswered(err) && !UNSETTLED_CODES.has(err.code);
}

class StorageError extends Error {
	constructor() {
		super("Couldn't save the deploy request in this browser; free up site storage and retry");
	}
}

/**
 * Creates a service or job and deploys it. One from a repository can carry on after steps an earlier
 * attempt finished: `resumed` is what a draft saved of them, and `onProgress` saves each attempt's.
 */
export function useDraftDeploy(
	workspaceId: string,
	env: Environment,
	{
		noun,
		onRetain,
		resumed,
		onProgress,
		readProgress,
		lockName,
		onVolume,
		readVolume,
	}: {
		noun: DeployNoun;
		/** Saves the resource while the first deployment of its image is unfinished. */
		onRetain?: ((job: RetainedJob | undefined) => void) | undefined;
		resumed?: SourceProgress | undefined;
		/** Saves the progress; false when it could not be stored. */
		onProgress?: ((progress: SourceProgress) => boolean) | undefined;
		/** The attempts of one draft run one at a time, across tabs, under this name. */
		lockName?: string | undefined;
		/** Saves a volume the deploy created, which a retry mounts. */
		onVolume?: ((created: { id: string; name: string; region: string }) => void) | undefined;
		/** The volume saved now, which another tab on the same draft may have created. */
		readVolume?: (() => DraftVolume | undefined) | undefined;
		/** The progress saved now; another tab on the same draft may have moved it since this one loaded. */
		readProgress?: (() => SourceProgress | undefined) | undefined;
	},
) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const [isPending, setIsPending] = useState(false);
	const [continuing, setContinuing] = useState(false);
	const [retainedResourceId, setRetainedResourceId] = useState<string | undefined>(resumed?.resourceId);
	const [deployError, setDeployError] = useState<DeployError | null>(
		resumed?.resourceId === undefined
			? null
			: { message: `An earlier attempt created this ${noun}. Deploy again to finish it.`, field: null },
	);
	const [progress, setProgress] = useState<SourceProgress>({ ...EMPTY_PROGRESS, ...resumed });

	const attempt = async (plan: DeployPlan, volumeId: string | undefined, image: string): Promise<Attempt> => {
		try {
			const deployments = createClient(DeploymentService, transport);
			const resources = createClient(ResourceService, transport);
			const { resourceId } = await resources.createResource(plan.resource);
			countCreatedResource(queryClient, transport, workspaceId);
			onRetain?.({ resourceId, failure: "unconfirmed" });
			try {
				await deployments.createDeployment(
					plan.deployment(resourceId, { type: "image", image }, crypto.randomUUID(), volumeId),
				);
			} catch (err) {
				const message = getErrorMessage(err, "Couldn't start the deployment");
				const field = apiFieldError(err);
				const outcome = await settleFailedDeploy(err, async () => await resources.deleteResource({ resourceId }));
				if (outcome === "removed") {
					onRetain?.(undefined);
					return {
						error: { message: `Couldn't deploy ${plan.image.trim()}: ${message}`, field },
						resourceId: undefined,
					};
				}
				onRetain?.({ resourceId, failure: outcome });
				const next = outcome === "unconfirmed" ? unconfirmedDeployText(noun) : leftText(noun);
				return { error: { message: `${message} ${next}`, field }, resourceId };
			}
			return { error: null, resourceId };
		} catch (err) {
			const error = { message: getErrorMessage(err, `Couldn't create the ${noun}`), field: apiFieldError(err) };
			return { error, resourceId: undefined };
		}
	};

	// Saves the plan's regions when they differ from the ones the resource stores in this environment. A
	// save whose reply was lost shows as equal on the next attempt, so it is never repeated.
	const saveRegions = async (resourceId: string, plan: DeployPlan) => {
		const resources = createClient(ResourceService, transport);
		const { resource } = await resources.getResource({ key: { case: "resourceId", value: resourceId } });
		const configuration = resource === undefined ? undefined : resourceConfiguration(resource, env.id);
		if (resource === undefined || configuration === undefined) {
			throw new Error(`The ${noun} has no configuration in ${env.name}`);
		}
		if (sameRegions(configuredRegions(resource, env.id), plan.regions)) return;
		await resources.updateResource({
			resourceId,
			environmentId: env.id,
			revision: configuration.revision,
			...plan.regionUpdate(configuration),
		});
	};

	// A resource from a repository is created, given its source, built and deployed in turn. Once it has a
	// build nothing is deleted: a failure leaves the resource, source and build logs, and a retry carries on.
	const attemptSource = async (
		plan: DeployPlan,
		source: SourceForm,
		done: SourceProgress,
		volumeId: string | undefined,
	): Promise<Attempt> => {
		let step = `create the ${noun}`;
		// Each finished step is kept at once, so a reload after it carries on from there.
		const record = () => {
			setProgress({ ...done });
			return onProgress?.({ ...done }) !== false;
		};
		// The resource of an earlier attempt was deleted meanwhile; the next attempt creates it again.
		const gone = (cause: unknown) => {
			Object.assign(done, EMPTY_PROGRESS);
			record();
			return new Error(`The ${noun} from the earlier attempt no longer exists. Deploy again to create it.`, { cause });
		};
		try {
			if (done.resourceId === undefined) {
				const created = await createClient(ResourceService, transport).createResource(plan.resource);
				countCreatedResource(queryClient, transport, workspaceId);
				done.resourceId = created.resourceId;
				done.regions = plan.regions;
				done.port = plan.port;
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
			const deployments = createClient(DeploymentService, transport);
			// A request an earlier attempt sent is settled first, resent as it was with its idempotency key, so
			// a reply that was lost, defaults that changed or another tab never produce a second deployment.
			step = "create the deployment";
			if (done.pending !== undefined && !done.deployed) {
				try {
					await deployments.createDeployment(fromJson(CreateDeploymentRequestSchema, done.pending));
					done.deployed = true;
				} catch (err) {
					// A lost reply or a server failure leaves it unknown whether the deployment exists.
					if (!createdNothing(err)) throw err;
				}
				done.pending = undefined;
				record();
			}
			const builds = createClient(BuildService, transport);
			// A failed or cancelled build can't be deployed, so a retry builds again.
			if (!done.deployed && done.buildId !== undefined) {
				step = "read the build";
				let built;
				try {
					({ build: built } = await builds.getBuild({ buildId: done.buildId }));
				} catch (err) {
					throw isNotFound(err) ? gone(err) : err;
				}
				if (isBuildDead(built)) {
					done.buildId = undefined;
					record();
				}
			}
			if (done.buildId === undefined) {
				step = "start the build";
				let build;
				try {
					({ build } = await builds.createGitHubBuild({ resourceId, environmentId: env.id }));
				} catch (err) {
					throw isNotFound(err) ? gone(err) : err;
				}
				if (build === undefined) throw new Error("The API returned no build");
				done.buildId = build.id;
				record();
			}
			step = "save the regions";
			try {
				await saveRegions(resourceId, plan);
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
				plan.deployment(resourceId, { type: BUILD_OUTPUT_TYPE, buildId: done.buildId }, crypto.randomUUID(), volumeId),
			);
			done.pending = toJson(CreateDeploymentRequestSchema, request);
			// Nothing is sent unless the request is kept: a retry has to resend it as it was.
			if (!record()) throw new StorageError();
			try {
				await deployments.createDeployment(request);
			} catch (err) {
				// The next attempt then sends what the form holds.
				if (createdNothing(err)) {
					done.pending = undefined;
					record();
				}
				throw err;
			}
			return { error: null, resourceId };
		} catch (err) {
			const reason = getErrorMessage(err, "Failed");
			const unconfirmed =
				step === "create the deployment" && !createdNothing(err) ? ` ${unconfirmedDeployText(noun)}` : "";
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

	// The volume comes first: when it can't be created, nothing else is.
	const withVolume = async (
		plan: DeployPlan,
		resourceId: string | undefined,
		run: (volumeId: string | undefined) => Promise<Attempt>,
	) => {
		const { volume } = plan;
		if (volume === undefined) return await run(undefined);
		const { region, sizeGib } = volume;
		const saved = readVolume?.();
		// A volume that exists keeps the name it was created with.
		const name = saved?.id === undefined ? volume.name : (saved.name ?? volume.name);
		let volumeId = volume.id ?? saved?.id;
		if (saved?.region !== undefined && saved.region !== region) {
			const message = `${name} is in ${saved.region}. Deploy there to use it.`;
			return { error: { message, field: null }, resourceId };
		}
		if (volumeId === undefined) {
			try {
				volumeId = await createStorage(transport, queryClient, workspaceId, env, {
					name,
					description: "",
					spec: { case: "volume", value: { region, sizeGib } },
				});
			} catch (err) {
				const message = `Couldn't create the volume ${name}: ${getErrorMessage(err, "Failed")}`;
				return { error: { message, field: null }, resourceId };
			}
			onVolume?.({ id: volumeId, name, region });
		}
		const result = await run(volumeId);
		if (result.error === null) return result;
		return { ...result, error: { ...result.error, note: `The volume ${name} was created and stays.` } };
	};

	// An image that can't be resolved stops the deploy before anything is created.
	const attemptImage = async (plan: DeployPlan, resourceId: string | undefined): Promise<Attempt> => {
		let image: string;
		try {
			({ image } = await resolveDraftImage(queryClient, transport, workspaceId, plan.image));
		} catch (err) {
			const error = { message: getErrorMessage(err, `Couldn't create the ${noun}`), field: apiFieldError(err) };
			return { error, resourceId: undefined };
		}
		return await withVolume(plan, resourceId, async (volumeId) => await attempt(plan, volumeId, image));
	};

	const deploy = async (plan: DeployPlan) => {
		setDeployError(null);
		setIsPending(true);
		// The progress is saved before the lock is released, so the next tab reads this attempt's result.
		const result = await exclusive(async () => {
			const done = { ...(plan.source === undefined ? progress : (readProgress?.() ?? progress)) };
			setContinuing(done.resourceId !== undefined);
			const { source } = plan;
			const finished =
				source === undefined
					? await attemptImage(plan, done.resourceId)
					: await withVolume(
							plan,
							done.resourceId,
							async (volumeId) => await attemptSource(plan, source, done, volumeId),
						);
			setRetainedResourceId(finished.resourceId);
			if (plan.source !== undefined) {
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
		/** The resource exists from an attempt, so its fields and address no longer change. */
		created: progress.resourceId !== undefined,
		/** The next or running attempt continues one that created the resource; its button reads Retry deployment. */
		retrying: progress.resourceId !== undefined && (isPending ? continuing : true),
		/** A deployment request was accepted or may have been, so what it sends no longer changes. */
		requestLocked: progress.deployed === true || progress.pending !== undefined,
		/** The repository is saved for the resource; changing the form no longer changes what a retry builds. */
		sourceLocked: progress.sourceSaved,
		deployError,
		deploy,
		clearError: () => {
			if (retainedResourceId === undefined) setDeployError(null);
		},
	};
}
