import type { ReactNode } from "react";
import type { DefaultServiceConfig } from "@gen/loco/config/v1/config_pb";
import { withCode } from "@/components/design/InlineCode";
import { clone, create, equals } from "@bufbuild/protobuf";
import type { Source } from "@gen/loco/github/v1/github_pb";
import {
	BuildSourceSchema,
	DeploymentSpecSchema,
	FailurePolicySchema,
	HealthCheckConfigSchema,
	RestartPolicy,
	type Deployment,
	type FailurePolicy,
	ObservabilityConfigSchema,
	type ObservabilityConfig,
	type DeploymentSpec,
	type HealthCheckConfig,
	type SourceCommit,
	type BuildSource,
} from "@gen/loco/deployment/v1/deployment_pb";
import type { VolumeMount } from "@gen/loco/deployment/v1/volume_pb";
import {
	RegionTargetSchema,
	type RegionTarget,
	type RunSettings,
	type ServiceSpec,
} from "@gen/loco/resource/v1/resource_pb";

import { getServiceSpec, regionTarget, specForRegions } from "@/lib/deployment-utils";
import { isEnvKey } from "@/lib/dotenv";
import {
	IMAGE_RE,
	type HealthForm,
	healthCheckSpec,
	commandError,
	healthTimeoutError,
	portRangeError,
	scalingError,
	scalingSpec,
	type Scaling,
} from "@/lib/new-resource";
import { SUBDOMAIN_RE } from "@/lib/app-domain";
import { nameError } from "@/lib/slug";
import { mountChange, type VolumeEdit } from "@/lib/volume-draft";

import { isDeployed, type RegionView } from "./model";
import { currentSources } from "./redeploy";

// These fields make up the environment's region map, which UpdateResource replaces in one request.
// The other spec fields redeploy its regions.
export const REGION_MAP_KEYS = ["regions", "scaling", "cpu", "memory"] as const;

export const PORT_NEEDS_DEPLOY = "The port can be changed once the service is deployed.";
export const OBSERVABILITY_NEEDS_DEPLOY = "The observability settings can be changed once the service is deployed.";
const IMAGE_BUILD = "image";
const WHOLE = /^\d+$/;
// The bounds the API enforces on a health check.
const MIN_HEALTH_INTERVAL = 5;
const MAX_HEALTH_TIMEOUT = 60;

export const RESTART_CHOICES = [
	{ value: "on-failure", label: "On failure", policy: RestartPolicy.ON_FAILURE },
	{ value: "always", label: "Always", policy: RestartPolicy.ALWAYS },
	{ value: "never", label: "Never", policy: RestartPolicy.NEVER },
] as const;

export type RestartChoice = (typeof RESTART_CHOICES)[number]["value"];

export const FAILURE_POLICY_KEYS = ["restartPolicy", "maxRestarts", "deployTimeout"] as const;

interface FailurePolicySettings {
	restartPolicy: RestartChoice;
	maxRestarts: string;
	/** Seconds. */
	deployTimeout: string;
	/** The API returned no usable failure policy, so the section cannot show or edit it. */
	failurePolicyMissing: boolean;
}

function failurePolicySettings(
	policy: FailurePolicy | undefined,
	defaults: DefaultServiceConfig,
): FailurePolicySettings {
	const choice = RESTART_CHOICES.find((c) => c.policy === policy?.restartPolicy);
	if (policy === undefined || choice === undefined) {
		return { restartPolicy: "on-failure", maxRestarts: "", deployTimeout: "", failurePolicyMissing: true };
	}
	const restarts = policy.maxRestarts > 0 ? policy.maxRestarts : (defaults.failurePolicy?.maxRestarts ?? 0);
	return {
		restartPolicy: choice.value,
		maxRestarts: restarts.toString(),
		deployTimeout: policy.deployTimeoutSeconds.toString(),
		failurePolicyMissing: false,
	};
}

/** `traceSampling` is the percent of new traces kept, as typed. */
export interface ObservabilitySettings {
	injectOtel: boolean;
	traceSampling: string;
}

/** The settings of `config`, with each one it leaves out taken from `fallback`. */
function observabilitySettings(
	config: ObservabilityConfig | undefined,
	fallback?: ObservabilityConfig,
): ObservabilitySettings {
	const injectOtel = config?.injectOtel ?? fallback?.injectOtel;
	const traceSampling = config?.traceSampling ?? fallback?.traceSampling;
	if (injectOtel === undefined || traceSampling === undefined) {
		throw new Error("The API returned incomplete observability settings");
	}
	return { injectOtel, traceSampling: traceSampling.toString() };
}

/**
 * A health check edit: the form every deployment with a port gets, without a check when it is off.
 * `toggled` marks an edit the switch started, which switching back undoes.
 */
export interface HealthEdit {
	form: HealthForm;
	toggled: boolean;
}

export interface SettingsDraft {
	name?: string;
	description?: string;
	image?: string;
	restartPolicy?: RestartChoice;
	maxRestarts?: string;
	/** Seconds. */
	deployTimeout?: string;
	observability?: ObservabilitySettings;
	scaling?: Record<string, Scaling>;
	cpu?: string;
	memory?: string;
	port?: string;
	/** The pending health check edit, kept until the user reverts it, discards it or it saves. */
	health?: HealthEdit | undefined;
	command?: string[];
	args?: string[];
	regions?: Record<string, boolean>;
	/** New variables in the order they were added. */
	added?: AddedVariable[];
	/** Variables to change in every deployment, by name. */
	env?: Record<string, string>;
	/** Variables to remove from every deployment. */
	removedEnv?: string[];
	isPublic?: boolean;
	subdomain?: string;
	appDomain?: string;
	/** The pending attach or detach of the volume. */
	volume?: VolumeEdit | undefined;
	/** The size the attached volume grows to, as typed. */
	volumeSize?: string | undefined;
}

export interface Baseline {
	slug: string;
	name: string;
	description: string;
	image: string;
	build?: BuildSource | undefined;
	restartPolicy: RestartChoice;
	maxRestarts: string;
	deployTimeout: string;
	failurePolicyMissing: boolean;
	observability: ObservabilitySettings;
	cpu: string;
	memory: string;
	port: string;
	/** The check the service runs; its fields hold the API defaults when it runs none. */
	health: HealthForm;
	/** The API's startup delay for a new check, in seconds; settings show no field for it. */
	healthDefaultDelay: number;
	/** Whether the resource stores a check that deployments without one inherit. */
	healthStored: boolean;
	command: string[];
	args: string[];
	scaling: Record<string, Scaling>;
	regions: Record<string, boolean>;
	isPublic: boolean;
	/** The attached volume. */
	volume?: VolumeMount | undefined;
	/** The settings the running deployments disagree on. Setting one to the value shown still changes the others. */
	mixed: ReadonlySet<keyof SettingsDraft>;
}

/** A variable added in the settings, before it has a name the deployments know. */
export interface AddedVariable {
	id: string;
	key: string;
	value: string;
}

function deployedRegions(regions: RegionView[]): RegionView[] {
	return regions.filter(isDeployed);
}

const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);

function mixedSettings(running: Deployment[]): ReadonlySet<keyof SettingsDraft> {
	const settings = running.flatMap((deployment) => {
		const svc = getServiceSpec(deployment);
		if (svc === undefined) return [];
		const { port, command, args, build, observability } = svc;
		return [{ port, command, args, image: build?.image, observability: observabilitySettings(observability) }];
	});
	const [first] = settings;
	if (first === undefined) return new Set();
	const keys = Object.keys(first) as (keyof typeof first)[];
	return new Set(keys.filter((key) => settings.some((other) => !same(other[key], first[key]))));
}

function templateRegion(regions: RegionView[]): RegionView | undefined {
	return deployedRegions(regions)[0];
}

export function baseline(
	slug: string,
	name: string,
	description: string,
	regions: RegionView[],
	configured: string[],
	isPublic: boolean,
	defaults: DefaultServiceConfig,
	failurePolicy: FailurePolicy | undefined,
	storedService?: ServiceSpec,
	storedRun?: RunSettings,
): Baseline {
	const templateView = templateRegion(regions);
	const template = templateView?.current;
	const svc = template === undefined ? undefined : getServiceSpec(template);
	// What runs, or what the next deployment runs while nothing does.
	const run = svc ?? storedRun;
	const size =
		svc === undefined ? storedTarget(storedService?.regions ?? {}, defaults) : regionTarget(svc, templateView?.name);
	const deployed = deployedRegions(regions);
	const running = deployed.flatMap((r) => (r.current === undefined ? [] : [r.current]));
	// The switch is on while any deployment with a port, or the resource itself, has a check.
	const check = running.map((d) => getServiceSpec(d)?.healthCheck).find(Boolean) ?? storedService?.healthCheck;
	const health = check ?? defaults.healthCheck;
	return {
		slug,
		name,
		description,
		image: run?.build?.image ?? "",
		build: run?.build,
		...failurePolicySettings(failurePolicy, defaults),
		observability:
			svc === undefined
				? observabilitySettings(storedService?.observability, defaults.observability)
				: observabilitySettings(svc.observability),
		cpu: size?.cpu ?? "",
		memory: size?.memory ?? "",
		port: (svc === undefined ? storedService?.routing?.port : svc.port)?.toString() ?? "",
		health: {
			enabled: check !== undefined,
			path: health?.path ?? "",
			interval: health?.intervalSeconds.toString() ?? "",
			timeout: health?.timeoutSeconds.toString() ?? "",
			failAfter: health?.failureThreshold.toString() ?? "",
		},
		healthDefaultDelay: defaults.healthCheck?.initialDelaySeconds ?? 0,
		healthStored: storedService?.healthCheck !== undefined,
		command: run?.command ?? [],
		args: run?.args ?? [],
		scaling: Object.fromEntries(
			deployed.map((r) => {
				const spec = regionTarget(r.current === undefined ? undefined : getServiceSpec(r.current), r.name);
				const replicas = spec?.minReplicas ?? defaults.minReplicas;
				const cpuTarget = spec?.scalers?.cpuTarget;
				return [
					r.name,
					{
						replicas,
						maxReplicas: spec?.scalers?.enabled ? (spec.maxReplicas ?? defaults.maxReplicas) : replicas,
						cpuTarget: cpuTarget === undefined || cpuTarget === 0 ? defaults.cpuTarget : cpuTarget,
					},
				];
			}),
		),
		regions: Object.fromEntries(regions.map((r) => [r.name, isDeployed(r) || configured.includes(r.name)])),
		isPublic,
		volume: storedRun?.volume,
		mixed: mixedSettings(running),
	};
}

export function resolved(draft: SettingsDraft, base: Baseline): Baseline {
	return {
		slug: base.slug,
		name: draft.name ?? base.name,
		description: draft.description ?? base.description,
		image: draft.image ?? base.image,
		restartPolicy: draft.restartPolicy ?? base.restartPolicy,
		maxRestarts: draft.maxRestarts ?? base.maxRestarts,
		deployTimeout: draft.deployTimeout ?? base.deployTimeout,
		failurePolicyMissing: base.failurePolicyMissing,
		observability: draft.observability ?? base.observability,
		cpu: draft.cpu ?? base.cpu,
		memory: draft.memory ?? base.memory,
		port: draft.port ?? base.port,
		health: draft.health?.form ?? base.health,
		healthDefaultDelay: base.healthDefaultDelay,
		healthStored: base.healthStored,
		command: draft.command ?? base.command,
		args: draft.args ?? base.args,
		scaling: { ...base.scaling, ...draft.scaling },
		regions: { ...base.regions, ...draft.regions },
		isPublic: draft.isPublic ?? base.isPublic,
		volume: base.volume,
		mixed: base.mixed,
	};
}

const SCALAR_KEYS = ["name", "description", "image", "cpu", "memory", "port"] as const;

/** Each health check field, the key its error shows under, and its change label. */
const HEALTH_FIELDS = [
	["path", "healthPath", "Health check path"],
	["interval", "healthInterval", "Health check interval"],
	["timeout", "healthTimeout", "Health check timeout"],
	["failAfter", "healthFailures", "Health check failure threshold"],
] as const;

type HealthErrorKey = (typeof HEALTH_FIELDS)[number][1];

function sameEntries(a: readonly string[], b: readonly string[]): boolean {
	return a.length === b.length && a.every((entry, i) => entry === b[i]);
}

const COMMAND_KEYS = ["command", "args"] as const;

function differs(a: string, b: string): boolean {
	return a.trim() !== b.trim();
}

/** The draft keys that hold a change from the baseline. The leave guard, save bar, Unsaved tags and menu dots all read it. */
export function changedFields(draft: SettingsDraft, base: Baseline): ReadonlySet<keyof SettingsDraft> {
	const next = resolved(draft, base);
	const kept = effectiveDraft(draft, base);
	const keys = new Set(
		Object.entries(kept)
			.filter(([, value]) => value !== undefined)
			.map(([key]) => key as keyof SettingsDraft),
	);
	const scaled = Object.keys(draft.scaling ?? {}).some((r) => !sameScaling(next.scaling[r], base.scaling[r]));
	const regionsChanged = Object.keys(next.regions).some((r) => next.regions[r] !== base.regions[r]);
	if (next.restartPolicy !== "on-failure") keys.delete("maxRestarts");
	if (!scaled) keys.delete("scaling");
	if (!regionsChanged) keys.delete("regions");
	// A domain choice only counts while the resource is made public.
	if (!keys.has("isPublic")) {
		keys.delete("subdomain");
		keys.delete("appDomain");
	}
	if (!variablesChanged(draft)) {
		keys.delete("added");
		keys.delete("env");
		keys.delete("removedEnv");
	}
	return keys;
}

/** The health edit after the switch turns on or off; turning it back undoes the pending one. */
export function switchHealth(edit: HealthEdit | undefined, base: Baseline, on: boolean): HealthEdit | undefined {
	if (edit?.toggled === true) return undefined;
	return { form: { ...(edit?.form ?? base.health), enabled: on }, toggled: true };
}

/** The health edit after a field changes; fields of a check being turned on stay part of that. */
export function editHealth(edit: HealthEdit | undefined, base: Baseline, patch: Partial<HealthForm>): HealthEdit {
	const form = { ...(edit?.form ?? base.health), ...patch };
	return { form, toggled: edit?.toggled ?? false };
}

/**
 * The draft's changes as the pending list names them: fields typed back to their baseline value are
 * left out, so nothing unlisted is validated, planned or saved. A field the running deployments
 * disagree on stays. The editor keeps the raw draft.
 */
export function effectiveDraft(draft: SettingsDraft, base: Baseline): SettingsDraft {
	const next = resolved(draft, base);
	const unchanged: Partial<Record<string, boolean>> = {
		...Object.fromEntries(SCALAR_KEYS.map((k) => [k, !differs(next[k], base[k])])),
		...Object.fromEntries(COMMAND_KEYS.map((k) => [k, sameEntries(next[k], base[k])])),
		restartPolicy: next.restartPolicy === base.restartPolicy,
		maxRestarts: !differs(next.maxRestarts, base.maxRestarts),
		deployTimeout: !differs(next.deployTimeout, base.deployTimeout),
		isPublic: next.isPublic === base.isPublic,
		observability:
			next.observability.injectOtel === base.observability.injectOtel &&
			!differs(next.observability.traceSampling, base.observability.traceSampling),
	};
	if (mountChange(draft.volume, base.volume) === undefined) unchanged["volume"] = true;
	return Object.fromEntries(
		Object.entries(draft).filter(([k]) => unchanged[k] !== true || base.mixed.has(k as keyof SettingsDraft)),
	);
}

/** The draft with the regions and scaling an attach leaves a service: the volume's region only, one replica. */
export function pinToVolume(
	draft: SettingsDraft,
	base: Baseline,
	attach: { region: string | undefined } | undefined,
): SettingsDraft {
	if (attach === undefined) return draft;
	const { region } = attach;
	const want = resolved(draft, base);
	const scaling = Object.entries(want.scaling).map(([name, value]): [string, Scaling] => [
		name,
		{ ...value, replicas: 1, maxReplicas: 1 },
	]);
	const pinned = { ...draft, scaling: Object.fromEntries(scaling) };
	// A stopped service stays stopped.
	const stopped = !Object.values(want.regions).includes(true);
	if (region === undefined || stopped) return pinned;
	const names = new Set([...Object.keys(base.regions), region]);
	return { ...pinned, regions: Object.fromEntries([...names].map((name) => [name, name === region])) };
}

export function omit(draft: SettingsDraft, keys: readonly (keyof SettingsDraft)[]): SettingsDraft {
	return Object.fromEntries(Object.entries(draft).filter(([k]) => !keys.some((key) => key === k)));
}

/** The draft a save can send: without its image where a repository builds the resource. */
export function savableDraft(draft: SettingsDraft, source: Source | undefined): SettingsDraft {
	return source === undefined ? draft : omit(draft, ["image"]);
}

export function domainsChange(draft: SettingsDraft, base: Baseline): "add" | "remove" | null {
	const isPublic = draft.isPublic ?? base.isPublic;
	if (isPublic === base.isPublic) return null;
	return isPublic ? "add" : "remove";
}

export type DraftErrors = Partial<
	Record<keyof SettingsDraft | HealthErrorKey | "traceSampling" | `scaling.${string}`, ReactNode>
>;

/** Fields whose errors show while the user types, before the first save attempt. */
export const LIVE_ERROR_KEYS = [
	...HEALTH_FIELDS.map(([, key]) => key),
	"health",
	"maxRestarts",
	"deployTimeout",
	"traceSampling",
	"command",
] as const;

function percent(value: string): boolean {
	return WHOLE.test(value.trim()) && Number(value.trim()) <= 100;
}

function positive(value: string): boolean {
	return WHOLE.test(value.trim()) && Number(value.trim()) > 0;
}

export function validateDraft(
	draft: SettingsDraft,
	base: Baseline,
	regions: RegionView[],
	served: string[],
	replicaLimit: number,
	env: Record<string, string>,
	hasDeployments: boolean,
	takenNames: ReadonlySet<string> = new Set(),
	volumeProblem: ReactNode = null,
): DraftErrors {
	const next = resolved(draft, base);
	// An attach saves the variables and regions with it, in one rollout.
	const attaches = draft.volume !== undefined && draft.volume !== null;
	const errors: DraftErrors = {};
	const commandProblem = commandError(next.command);
	if (commandProblem !== null) errors.command = commandProblem;
	for (const [region, scaling] of Object.entries(draft.scaling ?? {})) {
		const error = scalingError(scaling, replicaLimit);
		if (error !== null) errors[`scaling.${region}`] = error;
	}
	if (draft.name !== undefined) {
		const error = nameError(next.name, takenNames);
		if (error !== null) errors.name = error;
	}
	if (draft.image !== undefined && !IMAGE_RE.test(next.image.trim())) errors.image = "Use registry/repository:tag";
	if (draft.port !== undefined) {
		const portInvalid = next.port.trim() === "" ? "Enter a port number" : portRangeError(next.port);
		if (portInvalid !== null) errors.port = portInvalid;
		if (!regions.some(isDeployed)) errors.port = PORT_NEEDS_DEPLOY;
	}
	if (draft.health?.form.enabled === true) Object.assign(errors, healthErrors(draft.health.form));
	if (draft.health !== undefined && !servesPort(regions))
		errors.health = "The health check needs a running deployment that listens on a port.";
	const [variableProblem] = addedProblems(draft, env).values();
	if (variableProblem !== undefined) errors.added = variableProblem;
	// The API enforces the bounds and its message names them.
	if (draft.maxRestarts !== undefined && next.restartPolicy === "on-failure" && !positive(next.maxRestarts))
		errors.maxRestarts = "A whole number, at least 1";
	if (draft.deployTimeout !== undefined && !positive(next.deployTimeout))
		errors.deployTimeout = "Whole seconds, at least 1";
	if (draft.observability !== undefined && !percent(next.observability.traceSampling))
		errors.traceSampling = "A whole number from 0 to 100";
	if (draft.observability !== undefined && !regions.some(isDeployed)) errors.traceSampling = OBSERVABILITY_NEEDS_DEPLOY;
	if (!attaches && !Object.values(next.regions).some(Boolean)) errors.regions = "Keep at least one region";
	else if (regionMapChanged(draft, base) && hasDeployments)
		errors.regions =
			"Save region, size and scaling changes separately from image, port, health, observability and domain changes";
	// Each save rolls out once: variables and regions in one save would make two rollouts.
	else if (!attaches && regionMapChanged(draft, base) && variablesChanged(draft))
		errors.regions = "Save variables and region, size and scaling changes separately";
	if (volumeProblem !== null) errors.volume = volumeProblem;
	const deploysAlone = draft.port ?? draft.health ?? draft.observability;
	const alsoDeploys = deploysAlone !== undefined || domainsChange(draft, base) !== null;
	if (draft.volume !== undefined && alsoDeploys)
		errors.volume = "Save the volume separately from port, health, observability and domain changes";
	if (draft.volume === null && (draft.cpu ?? draft.memory) !== undefined)
		errors.volume = "Save the size change and the detach separately";
	if (domainsChange(draft, base) === "add") {
		if (draft.appDomain === undefined || !served.includes(draft.appDomain))
			errors.appDomain = "No app domain is served in every region";
		if (!SUBDOMAIN_RE.test(draft.subdomain ?? "")) errors.subdomain = "Use lowercase letters, digits and hyphens";
	}
	return errors;
}

function healthErrors(health: HealthForm): DraftErrors {
	const errors: DraftErrors = {};
	if (!health.path.startsWith("/")) errors.healthPath = "Start the path with /";
	const intervalValid = positive(health.interval) && Number(health.interval) >= MIN_HEALTH_INTERVAL;
	if (!intervalValid) errors.healthInterval = `Whole seconds, at least ${MIN_HEALTH_INTERVAL.toString()}`;
	const timeoutValid = positive(health.timeout) && Number(health.timeout) <= MAX_HEALTH_TIMEOUT;
	if (!timeoutValid) errors.healthTimeout = `Whole seconds, 1 to ${MAX_HEALTH_TIMEOUT.toString()}`;
	const order = intervalValid && timeoutValid ? healthTimeoutError(health.interval, health.timeout) : null;
	if (order !== null) errors.healthTimeout = order;
	if (!positive(health.failAfter)) errors.healthFailures = "A whole number, at least 1";
	return errors;
}

function failurePolicyChanges(next: Baseline, base: Baseline): string[] {
	const names: string[] = [];
	if (next.restartPolicy !== base.restartPolicy) names.push("Restart policy");
	if (next.restartPolicy === "on-failure" && differs(next.maxRestarts, base.maxRestarts)) names.push("Restart limit");
	if (differs(next.deployTimeout, base.deployTimeout)) names.push("Deploy timeout");
	return names;
}

export function failurePolicyChanged(draft: SettingsDraft, base: Baseline): boolean {
	return failurePolicyChanges(resolved(draft, base), base).length > 0;
}

/** The failure policy to store, from the resolved settings. */
export function failurePolicyFrom(next: Baseline): FailurePolicy {
	const choice = RESTART_CHOICES.find((c) => c.value === next.restartPolicy);
	return create(FailurePolicySchema, {
		restartPolicy: choice?.policy ?? RestartPolicy.UNSPECIFIED,
		maxRestarts: next.restartPolicy === "on-failure" ? Number(next.maxRestarts.trim()) : 0,
		deployTimeoutSeconds: Number(next.deployTimeout.trim()),
	});
}

function healthFrom(health: HealthForm, current: HealthCheckConfig | undefined, delay: number): HealthCheckConfig {
	const spec = healthCheckSpec({ ...health, path: health.path.trim() }, current?.initialDelaySeconds ?? delay);
	return create(HealthCheckConfigSchema, spec);
}

/** The check a deployment with a port runs after the edit: none once disabled, else the form with its own startup delay. */
function intendedHealth(
	edit: HealthEdit,
	current: HealthCheckConfig | undefined,
	delay: number,
): HealthCheckConfig | undefined {
	return edit.form.enabled ? healthFrom(edit.form, current, delay) : undefined;
}

/** Whether any running deployment listens on a port, so it can run a health check. */
function servesPort(regions: RegionView[]): boolean {
	return currentSources(regions).some(({ deployment }) => getServiceSpec(deployment)?.port !== undefined);
}

/** The build that runs a public image. */
export function imageBuild(image: string): BuildSource {
	return create(BuildSourceSchema, { type: IMAGE_BUILD, image: image.trim() });
}

function applyDraft(
	spec: DeploymentSpec,
	draft: SettingsDraft,
	base: Baseline,
	env: Record<string, string>,
): DeploymentSpec {
	const next = clone(DeploymentSpecSchema, spec);
	if (next.spec.case !== "service") return next;
	const svc = next.spec.value;
	const want = resolved(draft, base);
	if (draft.image !== undefined && want.image.trim() !== (svc.build?.image ?? "")) svc.build = imageBuild(draft.image);
	if (draft.port !== undefined) svc.port = Number(want.port.trim());
	if (draft.observability !== undefined)
		svc.observability = create(ObservabilityConfigSchema, {
			injectOtel: want.observability.injectOtel,
			traceSampling: Number(want.observability.traceSampling.trim()),
		});
	// A deployment without a port runs no health check.
	if (draft.health !== undefined && svc.port !== undefined)
		svc.healthCheck = intendedHealth(draft.health, svc.healthCheck, base.healthDefaultDelay);
	if (variablesChanged(draft)) svc.env = env;
	if (draft.command !== undefined) svc.command = want.command;
	if (draft.args !== undefined) svc.args = want.args;
	return next;
}

interface PlannedDeploy {
	/** The running deployment the spec edits. */
	baseDeploymentId: string;
	commit: SourceCommit | undefined;
	regions: string[];
	spec: DeploymentSpec;
}

/** The settings a deployment of the draft stores, as CreateDeployment's save_mask names them. */
export function savedPaths(draft: SettingsDraft): string[] {
	return [
		...(draft.image === undefined ? [] : ["build"]),
		...(variablesChanged(draft) ? ["env"] : []),
		...(draft.command === undefined ? [] : ["command"]),
		...(draft.args === undefined ? [] : ["args"]),
		...(draft.port === undefined ? [] : ["port"]),
	];
}

export function variablesChanged(draft: SettingsDraft): boolean {
	return namedAdded(draft).length > 0 || Object.keys(draft.env ?? {}).length > 0 || (draft.removedEnv ?? []).length > 0;
}

function namedAdded(draft: SettingsDraft): AddedVariable[] {
	return (draft.added ?? []).filter((row) => row.key.trim() !== "");
}

/** The variables deployments run with after the draft's changes. */
export function plainEnv(current: Record<string, string>, draft: SettingsDraft): Record<string, string> {
	const removed = new Set(draft.removedEnv ?? []);
	const kept = Object.entries({ ...current, ...draft.env }).filter(([name]) => !removed.has(name));
	const fresh = namedAdded(draft).map((row): [string, string] => [row.key.trim(), row.value]);
	return Object.fromEntries([...kept, ...fresh]);
}

/** Why each added variable cannot be saved, by its id. One already saved with the same value can. */
export function addedProblems(draft: SettingsDraft, current: Record<string, string>): Map<string, ReactNode> {
	const problems = new Map<string, ReactNode>();
	const added = draft.added ?? [];
	const counts = new Map<string, number>();
	for (const row of added) counts.set(row.key.trim(), (counts.get(row.key.trim()) ?? 0) + 1);
	const removed = new Set(draft.removedEnv ?? []);
	for (const row of added) {
		const key = row.key.trim();
		if (key === "") {
			if (row.value !== "") problems.set(row.id, "Enter a name for this value.");
		} else if (!isEnvKey(key)) problems.set(row.id, "Use letters, digits and underscores, not starting with a digit.");
		else if (
			(Object.hasOwn(current, key) && current[key] !== row.value && !removed.has(key)) ||
			(counts.get(key) ?? 0) > 1
		)
			problems.set(row.id, withCode`${key} is already a variable.`);
	}
	return problems;
}

/**
 * The deployments a save sends, planned against what runs now: one per running deployment whose
 * spec, with the draft applied, differs from the one it runs, to the regions it serves. Settings
 * plan once per render for validation and the Save label, and again when the save starts. `env` is
 * the full set of variables every deployment runs.
 */
export function planSave(
	regions: RegionView[],
	draft: SettingsDraft,
	base: Baseline,
	env: Record<string, string>,
): PlannedDeploy[] {
	// A save that attaches or detaches a volume rolls out through the stored run settings.
	if (draft.volume !== undefined) return [];
	const redeployAll = domainsChange(draft, base) !== null;
	// Removing a check the resource stores matters even where no deployment runs one.
	const removesStored = draft.health?.form.enabled === false && base.healthStored;
	return currentSources(regions).flatMap(({ deployment, regions: names }) => {
		const current = getServiceSpec(deployment);
		if (deployment.spec === undefined || current === undefined) return [];
		const spec = applyDraft(deployment.spec, draft, base, env);
		const changed = !equals(DeploymentSpecSchema, spec, deployment.spec);
		const storedRemoval = removesStored && current.port !== undefined;
		const needed = redeployAll || storedRemoval;
		if (!changed && !needed) return [];
		const sameImage = draft.image === undefined || draft.image.trim() === current.build?.image;
		return [
			{
				baseDeploymentId: deployment.id,
				regions: names,
				spec: specForRegions(spec, names),
				commit: sameImage ? deployment.commit : undefined,
			},
		];
	});
}

export function regionMapChanged(draft: SettingsDraft, base: Baseline): boolean {
	const next = resolved(draft, base);
	return (
		differs(next.cpu, base.cpu) ||
		differs(next.memory, base.memory) ||
		Object.keys(next.regions).some((r) => next.regions[r] !== (base.regions[r] ?? false)) ||
		Object.keys(draft.scaling ?? {}).some((r) => !sameScaling(next.scaling[r], base.scaling[r]))
	);
}

export function regionChanges(draft: SettingsDraft, base: Baseline): { rolling: string[]; stopping: string[] } {
	const want = resolved(draft, base);
	const resized = differs(want.cpu, base.cpu) || differs(want.memory, base.memory);
	const names = Object.keys(want.regions).toSorted();
	return {
		rolling: names.filter(
			(r) =>
				want.regions[r] === true &&
				(base.regions[r] !== true || resized || !sameScaling(want.scaling[r], base.scaling[r])),
		),
		stopping: names.filter((r) => want.regions[r] === false && base.regions[r] === true),
	};
}

function defaultTarget(defaults: DefaultServiceConfig): RegionTarget {
	return create(RegionTargetSchema, {
		cpu: defaults.cpu,
		memory: defaults.memory,
		...scalingSpec({
			replicas: defaults.minReplicas,
			maxReplicas: defaults.maxReplicas,
			cpuTarget: defaults.cpuTarget,
		}),
	});
}

/** What a region without its own size takes before a deployment: an enabled stored region's target, or the service defaults. */
function storedTarget(stored: Record<string, RegionTarget>, defaults: DefaultServiceConfig): RegionTarget {
	return Object.values(stored).find((target) => target.enabled && target.cpu !== "") ?? defaultTarget(defaults);
}

// regionTargets is the full region map to store, or undefined when the draft leaves it alone.
export function regionTargets(
	stored: Record<string, RegionTarget>,
	draft: SettingsDraft,
	base: Baseline,
	defaults: DefaultServiceConfig,
): Record<string, RegionTarget> | undefined {
	if (!regionMapChanged(draft, base)) return undefined;
	const want = resolved(draft, base);
	const fallback = Object.values(want.scaling)[0];
	const targets = { ...stored };
	for (const [name, on] of Object.entries(want.regions)) {
		const kept = stored[name];
		if (!on) {
			if (kept !== undefined) targets[name] = create(RegionTargetSchema, { ...kept, enabled: false });
			continue;
		}
		// With nothing running there is no scaling to edit, and a region keeps the size the draft leaves alone.
		if (fallback === undefined) {
			const source = kept?.cpu ? kept : storedTarget(stored, defaults);
			targets[name] = create(RegionTargetSchema, {
				...source,
				enabled: true,
				cpu: draft.cpu ?? source.cpu,
				memory: draft.memory ?? source.memory,
			});
			continue;
		}
		const scaling =
			want.scaling[name] ??
			(kept === undefined || kept.minReplicas === 0
				? fallback
				: {
						replicas: kept.minReplicas,
						maxReplicas: kept.maxReplicas,
						cpuTarget: kept.scalers?.cpuTarget ?? fallback.cpuTarget,
					});
		// A region being turned on takes the size shown; one that is on keeps its own.
		const own = kept?.enabled && kept.cpu ? kept : want;
		targets[name] = create(RegionTargetSchema, {
			enabled: true,
			cpu: draft.cpu ?? own.cpu,
			memory: draft.memory ?? own.memory,
			...scalingSpec(scaling),
		});
	}
	return targets;
}

/** Whether the regions a resource runs in scale differently today. */
export function scalingDiffers(base: Baseline): boolean {
	const [first, ...rest] = Object.values(base.scaling);
	return rest.some((scaling) => !sameScaling(scaling, first));
}

function sameScaling(a: Scaling | undefined, b: Scaling | undefined): boolean {
	return (
		a?.replicas === b?.replicas &&
		a?.maxReplicas === b?.maxReplicas &&
		(a?.replicas === a?.maxReplicas || a?.cpuTarget === b?.cpuTarget)
	);
}
