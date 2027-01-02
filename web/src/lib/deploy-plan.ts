import { clone, create, type MessageInitShape } from "@bufbuild/protobuf";
import type { DefaultServiceConfig } from "@gen/loco/config/v1/config_pb";
import type { BuildSourceSchema, CreateDeploymentRequestSchema } from "@gen/loco/deployment/v1/deployment_pb";
import { DomainSource } from "@gen/loco/domain/v1/domain_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import {
	JobSpecSchema,
	ResourceType,
	type CreateResourceRequestSchema,
	type ResourceEnvironment,
	type UpdateResourceRequestSchema,
} from "@gen/loco/resource/v1/resource_pb";

import type { SourceForm } from "@/lib/github-source";
import { jobDeploymentSpec, regionSizes, type JobCreateForm } from "@/lib/job-form";
import { envVars, healthCheckSpec, scalingSpec, type NewResourceForm } from "@/lib/new-resource";

type Build = MessageInitShape<typeof BuildSourceSchema>;

/** The volume a draft mounts; one without an id is created by the deploy. */
export interface PlanVolume {
	id: string | undefined;
	name: string;
	region: string;
	sizeGib: number;
	path: string;
	/** Empty runs as the image's own user. */
	user: string;
}

function mounted(volume: PlanVolume | undefined, volumeId: string | undefined) {
	if (volume === undefined || volumeId === undefined) return {};
	const { path, user } = volume;
	return { volume: { volumeId, path, ...(user === "" ? {} : { user: BigInt(user) }) } };
}

/** What a draft creates and deploys. */
export interface DeployPlan {
	/** Empty when the draft builds from a repository. */
	image: string;
	source: SourceForm | undefined;
	regions: string[];
	volume?: PlanVolume | undefined;
	/** Empty for a resource that listens on no port. */
	port: string;
	resource: MessageInitShape<typeof CreateResourceRequestSchema>;
	deployment: (
		resourceId: string,
		build: Build,
		idempotencyKey: string,
		volumeId?: string,
	) => MessageInitShape<typeof CreateDeploymentRequestSchema>;
	/** The change that stores the plan's regions in the resource's configuration. */
	regionUpdate: (stored: ResourceEnvironment) => MessageInitShape<typeof UpdateResourceRequestSchema>;
}

export function servicePlan(
	workspaceId: string,
	env: Environment,
	form: NewResourceForm,
	defaults: DefaultServiceConfig,
	volume?: PlanVolume,
): DeployPlan {
	const port = form.port.trim() === "" ? undefined : Number(form.port);
	const replicas = { cpu: form.cpu.trim(), memory: form.memory.trim(), ...scalingSpec(form) };
	const healthCheck = healthCheckSpec(form.health, defaults.healthCheck?.initialDelaySeconds ?? 0);
	const health = healthCheck === undefined ? {} : { healthCheck };
	const targets = Object.fromEntries(form.regions.map((r) => [r, { enabled: true, ...replicas }]));
	return {
		image: form.image,
		source: form.source,
		regions: form.regions,
		volume,
		port: form.port,
		resource: {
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
			spec: { spec: { case: "service", value: { routing: { port }, regions: targets, ...health } } },
		},
		deployment: (resourceId, build, idempotencyKey, volumeId) => ({
			resourceId,
			regions: form.regions,
			environmentId: env.id,
			idempotencyKey,
			spec: {
				spec: {
					case: "service",
					value: {
						build,
						regions: Object.fromEntries(form.regions.map((r) => [r, replicas])),
						env: Object.fromEntries(envVars(form.vars)),
						port,
						command: form.command,
						args: form.args,
						...health,
						...mounted(volume, volumeId),
					},
				},
			},
		}),
		regionUpdate: () => ({ regions: { targets } }),
	};
}

export function jobPlan(
	workspaceId: string,
	env: Environment,
	form: JobCreateForm,
	source: SourceForm | undefined,
	volume?: PlanVolume,
): DeployPlan {
	const sizes = regionSizes(form, {}, true);
	const targets = Object.fromEntries(Object.entries(sizes).map(([r, size]) => [r, { enabled: true, ...size }]));
	const description = form.description.trim();
	const settings = {
		regions: targets,
		schedule: form.schedule.trim(),
		timeZone: form.timeZone.trim(),
		timeoutSeconds: Number(form.timeoutSeconds),
		retries: Number(form.retries),
	};
	return {
		image: form.image,
		source,
		regions: form.regions,
		volume,
		port: "",
		resource: {
			workspaceId,
			environmentId: env.id,
			name: form.name,
			type: ResourceType.JOB,
			...(description === "" ? {} : { description }),
			spec: { spec: { case: "job", value: settings } },
		},
		deployment: (resourceId, build, idempotencyKey, volumeId) => ({
			resourceId,
			regions: form.regions,
			environmentId: env.id,
			idempotencyKey,
			spec: {
				spec: {
					case: "job",
					value: {
						...jobDeploymentSpec(form, build, Object.fromEntries(envVars(form.vars)), sizes),
						...mounted(volume, volumeId),
					},
				},
			},
		}),
		// The update replaces the job's configuration, so only its regions differ from the stored one.
		regionUpdate: ({ spec }) => {
			if (spec?.spec.case !== "job") throw new Error("The stored configuration is not a job's");
			const job = clone(JobSpecSchema, spec.spec.value);
			job.regions = create(JobSpecSchema, { regions: targets }).regions;
			return { job };
		},
	};
}
