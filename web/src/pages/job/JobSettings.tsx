import { Code, ConnectError } from "@connectrpc/connect";
import { callUnaryMethod, useMutation, useQuery, useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { useState } from "react";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import { getSource } from "@gen/loco/github/v1/github-GitHubService_connectquery";
import type { BuildSource, JobDeploymentSpec } from "@gen/loco/deployment/v1/deployment_pb";
import {
	getResource,
	getResourceEnv,
	listRegions,
	updateResource,
} from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { JobSpec, Resource } from "@gen/loco/resource/v1/resource_pb";

import { useHeldRead } from "@/hooks/useHeldError";
import { useKeyedDeployment } from "@/hooks/useKeyedDeployment";
import { ErrorState, PartialError } from "@/components/design/ErrorState";
import { DangerZone } from "@/components/design/DangerZone";
import { EmptyState } from "@/components/design/EmptyState";
import { Field } from "@/components/design/Field";
import { InlineCode } from "@/components/design/InlineCode";
import { Input } from "@/components/design/Input";
import { Notice } from "@/components/design/Notice";
import { SaveBar } from "@/components/design/SaveBar";
import { Skeleton } from "@/components/design/Skeleton";
import { StartCommandFields } from "@/components/design/StartCommandFields";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useFieldEdits } from "@/hooks/useFieldEdits";
import { resolveDraftImage, useImageCheck } from "@/hooks/useImageCheck";
import { NEEDS_ADMIN, NEEDS_WRITE } from "@/hooks/useMyScopes";
import { useRailpackStart } from "@/hooks/useRailpackStart";
import { useTakenKeys } from "@/hooks/useTakenKeys";
import { jobSettingsErrors, mergeVars, regionSizes, type JobCreateForm, type JobSize } from "@/lib/job-form";
import { joinImage, splitImage } from "@/lib/image";
import { getErrorMessage } from "@/lib/error-handler";
import { isRevisionConflict } from "@/lib/github-source";
import { envError, envVars, imageError, type EnvRow } from "@/lib/new-resource";
import { resourceConfiguration } from "@/lib/resource-regions";
import { environmentStatus } from "@/lib/resource-status";
import { sizeOptions } from "@/lib/sizing";
import type { VolumeEdit } from "@/lib/volume-draft";
import { mountOf, useVolumeSave } from "@/pages/volume/useVolumeSave";
import { useVolumeEditor } from "@/pages/volume/useVolumeEditor";
import { VolumeEditor } from "@/pages/volume/VolumeEditor";
import { invalidateResourceSettings } from "@/hooks/workspace-resources";
import { derivedSlugError, nameError } from "@/lib/slug";
import { toast } from "@/lib/toast";
import { ChangedNotice } from "@/pages/resource/ChangedNotice";
import { MANAGED_NOTICE_ID, ManagedNotice } from "@/pages/resource/ManagedNotice";
import { LeaveGuard } from "@/pages/resource/LeaveGuard";
import { SettingsBlock } from "@/pages/resource/SettingsSections";
import { withCode } from "@/components/design/InlineCode";
import { SettingsNav } from "@/pages/resource/SettingsNav";
import { NO_REDEPLOY } from "@/pages/resource/useSaveSettings";
import { SourceSection } from "@/pages/resource/SourceSection";
import { LimitFields, RegionFields, SizeFields } from "@/pages/resources/JobSettingsFields";

import { JobScheduleEditor } from "./JobScheduleEditor";
import { EnvEditor } from "@/pages/resources/DraftSections";

interface JobSettingsForm extends JobCreateForm {
	description: string;
}

const NAV = [
	{ id: "set-schedule", label: "Schedule" },
	{ id: "set-source", label: "Source" },
	{ id: "set-command", label: "Start command" },
	{ id: "set-env", label: "Variables" },
	{ id: "set-size", label: "Size" },
	{ id: "set-region", label: "Regions" },
	{ id: "set-volume", label: "Volume" },
	{ id: "set-limits", label: "Retries and time limit" },
	{ id: "set-general", label: "General" },
	{ id: "set-danger", label: "Danger zone" },
];

const SETTINGS_KEYS = ["schedule", "timeZone", "regions", "cpu", "memory", "retries", "timeoutSeconds"] as const;
const CONTAINER_KEYS = ["image", "command", "args"] as const;

/** The section that shows each field; the save merges variables one by one. */
const SECTIONS: Record<Exclude<keyof JobSettingsForm, "vars">, string> = {
	schedule: "Schedule",
	timeZone: "Schedule",
	image: "Source",
	command: "Start command",
	args: "Start command",
	cpu: "Size",
	memory: "Size",
	regions: "Regions",
	retries: "Retries and time limit",
	timeoutSeconds: "Retries and time limit",
	name: "General",
	description: "General",
};

function varRows(env: Record<string, string>): EnvRow[] {
	return Object.entries(env)
		.toSorted(([a], [b]) => a.localeCompare(b))
		.map(([key, value]) => ({ id: key, key, value }));
}

function sizesOf(config: JobSpec | undefined, version: JobDeploymentSpec | undefined): Record<string, JobSize> {
	const sized = (name: string, target: { cpu?: string | undefined; memory?: string | undefined }) =>
		[name, { cpu: target.cpu ?? "", memory: target.memory ?? "" }] as const;
	const entries =
		config === undefined
			? Object.entries(version?.regions ?? {}).map(([name, target]) => sized(name, target))
			: Object.entries(config.regions).map(([name, target]) => sized(name, target));
	return Object.fromEntries(entries);
}

/** What the form shows before any edit: the configuration, else the version running. */
function baseline(
	resource: Resource,
	config: JobSpec | undefined,
	version: JobDeploymentSpec | undefined,
	container: Partial<Pick<JobDeploymentSpec, "command" | "args" | "env">> | undefined,
	image: string,
): JobSettingsForm {
	const sizes = sizesOf(config, version);
	const names = Object.entries(config?.regions ?? {})
		.filter(([, target]) => target.enabled)
		.map(([name]) => name);
	const regions = (config === undefined ? Object.keys(sizes) : names).toSorted();
	const size = sizes[regions[0] ?? ""];
	return {
		name: resource.name,
		description: resource.description ?? "",
		image,
		schedule: config?.schedule ?? version?.schedule ?? "",
		timeZone: config?.timeZone ?? version?.timeZone ?? "",
		regions,
		cpu: size?.cpu ?? "",
		memory: size?.memory ?? "",
		command: container?.command ?? [],
		args: container?.args ?? [],
		retries: (config?.retries ?? version?.retries ?? 0).toString(),
		// Empty is unset: the installation's default applies.
		timeoutSeconds: (config ?? version)?.timeoutSeconds?.toString() ?? "",
		vars: varRows(container?.env ?? {}),
	};
}

function sameVars(a: readonly EnvRow[], b: readonly EnvRow[]): boolean {
	const sorted = (rows: readonly EnvRow[]) =>
		JSON.stringify(Object.entries(envVars([...rows])).toSorted(([x], [y]) => x.localeCompare(y)));
	return sorted(a) === sorted(b);
}

function differs<K extends keyof JobSettingsForm>(form: JobSettingsForm, base: JobSettingsForm, keys: readonly K[]) {
	return keys.filter((key) => JSON.stringify(form[key]) !== JSON.stringify(base[key]));
}

/** What the next run starts from. */
function sourceHint(
	fromRepository: boolean,
	build: BuildSource | undefined,
	image: string,
	managed: boolean,
): ReactNode {
	if (!fromRepository) {
		const hint = "Each run starts a fresh container from this image.";
		return managed ? hint : `${hint} Saving a new image deploys a new version.`;
	}
	if (build === undefined) return "Each run starts a fresh container from a build of this repository.";
	if (build.type !== "image") return "Each run starts a fresh container from the latest deployed build.";
	return withCode`Runs still use the image ${image} until a build of the repository is deployed, such as with Deploy latest under Deployments.`;
}

/**
 * The settings of a job. Schedule, size and region changes save to its configuration. A changed image,
 * command or variable deploys a new version; where nothing runs, a command or variable is only stored.
 */
export function JobSettingsView({
	resource,
	environmentId,
	config,
	version,
	image,
	build,
	canWrite,
	canDelete,
	onDelete,
	onSaved,
	nextMs,
	nowMs,
}: {
	resource: Resource;
	environmentId: string;
	config: JobSpec | undefined;
	version: JobDeploymentSpec | undefined;
	image: string;
	/** The build the running version came from. */
	build: BuildSource | undefined;
	canWrite: boolean;
	canDelete: boolean;
	onDelete: () => void;
	onSaved: () => Promise<void>;
	/** The upcoming run times of the saved schedule. */
	nextMs: readonly number[];
	nowMs: number;
}) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const { activeOrgId } = useOrgWorkspace();
	const { environments } = useEnvironments();
	const env = environments.find((candidate) => candidate.id === environmentId);
	const configQuery = useQuery(getConfig, {});
	// Listing regions needs workspace read; without it the form still edits the regions the job has.
	const regionsQuery = useQuery(listRegions, { environmentId });
	const update = useMutation(updateResource);
	const deploy = useKeyedDeployment();
	const configuration = resourceConfiguration(resource, environmentId);
	const nothingRuns = !(environmentStatus(resource, environmentId)?.regions ?? []).some((r) => r.deploymentId !== "");
	// Where nothing runs, the newest version can differ from what is stored for the next one.
	const container = nothingRuns ? configuration?.run : version;
	const base = baseline(resource, config, version, container, image);
	const { form: edited, edits, from, patch, drop, clear, changed, yieldConflicts } = useFieldEdits(base, SECTIONS);
	const [generation, setGeneration] = useState(0);
	const [saving, setSaving] = useState(false);
	const [error, setError] = useState<string | null>(null);
	const sourceQuery = useQuery(getSource, { resourceId: resource.id, environmentId });
	const source = sourceQuery.data?.source;
	// The image is the user's to edit only once the API says no repository builds it.
	const imageEditable = sourceQuery.isSuccess && source === undefined;
	const managed = resource.partial !== undefined;
	const [volumeEdit, setVolumeEdit] = useState<VolumeEdit | undefined>();
	const [volumeGrowth, setVolumeGrowth] = useState<string | undefined>();
	const [volumeTried, setVolumeTried] = useState(false);
	const volumeSave = useVolumeSave();
	const volume = useVolumeEditor({
		resource,
		environmentId,
		env,
		edit: managed ? undefined : volumeEdit,
		growth: managed ? undefined : volumeGrowth,
	});
	const savesVolume = volume.edit !== undefined;
	const attaches = volume.edit !== undefined && volume.edit !== null;
	const grows = volumeGrowth !== undefined && volume.values.size !== volume.savedSize?.toString();
	// An edit made before loco.yaml took the job over is neither shown nor saved, apart from the name.
	const typed: JobSettingsForm = managed
		? { ...base, name: edited.name }
		: { ...edited, ...(imageEditable ? {} : { image: base.image }) };
	// A job with no region stays without one.
	const pinned = typed.regions.length === 0 ? undefined : volume.attach?.region;
	const form = pinned === undefined ? typed : { ...typed, regions: [pinned] };
	const droppedImageEdit = source !== undefined && edits.image !== undefined && edits.image !== base.image;
	const imageEdited = form.image !== base.image;
	const imageCheck = useImageCheck(resource.workspaceId, imageEdited ? form.image : "");
	const railpack = useRailpackStart(imageEdited ? undefined : build, imageEdited ? undefined : source);
	const nameEdited = form.name.trim() !== base.name;
	const taken = useTakenKeys(resource.workspaceId, nameEdited ? [form.name] : [], [], resource.id);
	const descriptionEdited = form.description !== base.description;
	const settingsChanges = differs(form, base, SETTINGS_KEYS);
	const containerChanges = differs(form, base, CONTAINER_KEYS);
	const varsChanged = !sameVars(form.vars, from.vars) && !sameVars(form.vars, base.vars);
	const names = [
		...(nameEdited ? ["name"] : []),
		...(descriptionEdited ? ["description"] : []),
		...settingsChanges,
		...containerChanges,
		...(varsChanged ? ["variables"] : []),
		...(savesVolume ? ["volume"] : []),
		...(grows && !savesVolume ? ["volume size"] : []),
	];
	const jobDefaults = configQuery.data?.jobDefaults;
	// An empty time limit passes as the default it stands for.
	const timeoutSeconds = form.timeoutSeconds || (jobDefaults?.timeoutSeconds.toString() ?? "");
	const errors = jobDefaults === undefined ? {} : jobSettingsErrors({ ...form, timeoutSeconds }, jobDefaults);
	const nameProblem = nameEdited
		? (nameError(form.name.trim(), taken.names) ?? derivedSlugError(form.name.trim(), taken.slugs))
		: null;
	const imageProblem = imageEdited ? (imageError(form.image) ?? imageCheck.error) : null;
	const problems = [
		Object.keys(errors).length > 0,
		envError(form.vars) !== null,
		imageProblem !== null,
		nameProblem !== null,
	];
	let blocked: string | null = null;
	if (taken.problem !== null) blocked = `${taken.problem}.`;
	else if (nameEdited && !taken.ready) blocked = "Resource names must load before saving.";
	else if (problems.some(Boolean)) blocked = "Fix the highlighted fields first.";
	// Variables and the command of a running job are saved by deploying its build.
	const needsBuild = build === undefined && !imageEdited && !nothingRuns;
	if (needsBuild && !savesVolume && (containerChanges.length > 0 || varsChanged)) {
		blocked = imageEditable
			? "Enter an image to deploy these changes."
			: "This job has no deployment, so its command and variables can't be saved here.";
	}
	const defaults = configQuery.data;
	const configError = useHeldRead(configQuery);
	const regions = regionsQuery.data?.regions ?? [];
	const regionsError = useHeldRead(regionsQuery);
	const regionsFailed = regionsError !== null && ConnectError.from(regionsError).code !== Code.PermissionDenied;
	const existing = sizesOf(config, version);
	const sizesDiffer = new Set(Object.values(existing).map((s) => `${s.cpu}/${s.memory}`)).size > 1;

	if (env === undefined)
		return <EmptyState title="No environment">This job has no environment to configure.</EmptyState>;
	if (configError !== null) {
		return <ErrorState error={configError} what="the settings" rpc={getConfig} onRetry={configQuery.refetch} />;
	}
	const regionsLoading = regionsQuery.isPending && regionsError === null;
	if (defaults === undefined || regionsLoading) {
		return (
			<div role="status" aria-label="Loading settings" className="flex flex-col gap-3">
				<Skeleton className="h-14 w-full" />
				<Skeleton className="h-40 w-full" />
			</div>
		);
	}

	// The one deployment live in every region of the form, or "" where they differ or a region runs none.
	const liveDeployment = (read: Resource | undefined) => {
		const live = read === undefined ? [] : (environmentStatus(read, environmentId)?.regions ?? []);
		const ids = new Set(form.regions.map((name) => live.find((r) => r.region === name)?.deploymentId ?? ""));
		const [id = ""] = ids;
		return ids.size === 1 ? id : "";
	};
	/** Refuses the save when what the job runs changed since the page loaded it; returns the deployment to edit. */
	const readUnchanged = async (loaded?: string) => {
		const { resource: latest } = await callUnaryMethod(transport, getResource, {
			key: { case: "resourceId", value: resource.id },
		});
		const revision = latest === undefined ? undefined : resourceConfiguration(latest, environmentId)?.runRevision;
		const live = liveDeployment(latest);
		const runChanged = revision !== configuration?.runRevision;
		const redeployed = loaded !== undefined && live !== loaded;
		if (runChanged || redeployed) {
			throw new ConnectError(
				`${resource.name} changed while you were saving. Check its settings and save again.`,
				Code.FailedPrecondition,
			);
		}
		return live;
	};

	const save = async () => {
		if (yieldConflicts()) {
			setError(null);
			setGeneration((g) => g + 1);
			return;
		}
		setVolumeTried(true);
		if ((savesVolume || grows) && volume.problem !== null) return;
		setSaving(true);
		setError(null);
		volumeSave.reset();
		const containerChanged = containerChanges.length > 0 || varsChanged;
		// A save that attaches or detaches a volume rolls the container settings out through the stored run settings.
		const storesContainer = !savesVolume && containerChanged && nothingRuns && !imageEdited;
		let updated = false;
		try {
			const settingsChanged = settingsChanges.length > 0;
			const savesSettings = settingsChanged && !attaches;
			const updates = nameEdited || descriptionEdited || savesSettings;
			let editing = liveDeployment(resource);
			// The API refuses an edit of a replaced deployment. The page checks where it can't, and before settings save without one.
			if (!savesVolume && containerChanged && (editing === "" || updates)) await readUnchanged(editing);
			const sizes = regionSizes(form, existing, settingsChanges.includes("cpu") || settingsChanges.includes("memory"));
			const jobSettings = () => ({
				environmentId,
				revision: configuration?.revision ?? 0n,
				job: {
					...(config === undefined ? {} : { paused: config.paused, observability: config.observability }),
					schedule: form.schedule.trim(),
					timeZone: form.timeZone.trim() === "" ? "UTC" : form.timeZone.trim(),
					...(form.timeoutSeconds === "" ? {} : { timeoutSeconds: Number(form.timeoutSeconds) }),
					retries: Number(form.retries),
					regions: Object.fromEntries(
						Object.entries(sizes).map(([region, size]) => [region, { enabled: true, ...size }]),
					),
				},
			});
			const { grow } = volume.plan();
			if (grow !== undefined) {
				await volumeSave.grow(grow, environmentId);
				setVolumeGrowth(undefined);
			}
			if (updates) {
				await update.mutateAsync({
					resourceId: resource.id,
					...(nameEdited ? { name: form.name.trim() } : {}),
					...(descriptionEdited ? { description: form.description.trim() } : {}),
					...(savesSettings ? jobSettings() : {}),
				});
				updated = true;
				await onSaved();
				drop(["name", "description", ...(savesSettings ? SETTINGS_KEYS : [])]);
			}
			// Saved settings roll out as a new version of the job, which the deployment then edits.
			if (containerChanged && updated) editing = await readUnchanged();
			const readEnv = async () =>
				mergeVars(
					(await callUnaryMethod(transport, getResourceEnv, { resourceId: resource.id, environmentId })).env,
					from.vars,
					form.vars,
				);
			if (savesVolume) {
				const plan = volume.plan();
				let picked = volume.edit;
				if (picked) {
					picked = await volumeSave.create(plan, picked);
					// A failure past this point leaves the created volume picked.
					setVolumeEdit(picked);
				}
				const mount = mountOf(picked);
				try {
					await update.mutateAsync({
						resourceId: resource.id,
						environmentId,
						...(attaches && settingsChanged ? jobSettings() : {}),
						runRevision: configuration?.runRevision ?? 0n,
						run: {
							...(imageEdited
								? {
										build: {
											type: "image",
											image: (await resolveDraftImage(queryClient, transport, resource.workspaceId, form.image)).image,
										},
									}
								: {}),
							env: varsChanged ? await readEnv() : (configuration?.run?.env ?? {}),
							command: containerChanged ? form.command : (configuration?.run?.command ?? []),
							args: containerChanged ? form.args : (configuration?.run?.args ?? []),
							// The API detaches a volume that `run` leaves out.
							...(mount === undefined ? {} : { volume: mount }),
						},
					});
				} catch (err) {
					throw volumeSave.refused(err, plan, mount?.path ?? "");
				} finally {
					await invalidateResourceSettings(queryClient, transport, resource.workspaceId);
				}
				setVolumeEdit(undefined);
				await onSaved();
			} else if (storesContainer) {
				await update.mutateAsync({
					resourceId: resource.id,
					environmentId,
					runRevision: configuration?.runRevision ?? 0n,
					run: {
						env: await readEnv(),
						command: form.command,
						args: form.args,
						// The API detaches a volume that `run` leaves out.
						...(configuration?.run?.volume === undefined ? {} : { volume: configuration.run.volume }),
					},
				});
				await onSaved();
			} else if (containerChanged) {
				const vars = await readEnv();
				const nextBuild =
					imageEdited || build === undefined
						? {
								type: "image",
								image: (await resolveDraftImage(queryClient, transport, resource.workspaceId, form.image)).image,
							}
						: build;
				const paths = [
					...(imageEdited ? ["build"] : []),
					...(varsChanged ? ["env"] : []),
					...containerChanges.filter((key) => key !== "image"),
				];
				try {
					await deploy({
						resourceId: resource.id,
						environmentId,
						regions: form.regions,
						...(editing === "" ? {} : { baseDeploymentId: editing, saveMask: { paths } }),
						spec: {
							spec: {
								case: "job",
								value: {
									build: nextBuild,
									env: vars,
									command: form.command,
									args: form.args,
								},
							},
						},
					});
				} catch (err) {
					// A refusal for another reason, such as an unknown secret, passes this and shows as it is.
					if (isRevisionConflict(err)) await readUnchanged(editing);
					throw err;
				}
				await onSaved();
			}
			// The settings save can place the job, and the stored command and variables then roll out.
			if (storesContainer && editing === "")
				toast.success(withCode`Saved ${form.name.trim()}`, { description: NO_REDEPLOY });
			else toast.success("Saved");
			setVolumeEdit(undefined);
			setVolumeGrowth(undefined);
			setVolumeTried(false);
			clear();
		} catch (err) {
			if (isRevisionConflict(err)) await onSaved();
			const message = getErrorMessage(err, "Couldn't save the settings");
			const stored = [containerChanges.length > 0 ? "start command" : "", varsChanged ? "variables" : ""];
			const unsaved = storesContainer
				? `the ${stored.filter(Boolean).join(" and ")} did not`
				: "the new version did not deploy";
			setError(updated && containerChanged ? `The settings saved, but ${unsaved}. ${message}` : message);
		} finally {
			setSaving(false);
		}
	};

	const disabled = managed || !canWrite || saving;
	// Attached until a save detaches it.
	const held = volume.mount !== undefined || volume.attached;
	const { repository, reference } = splitImage(form.image);
	const setImage = (nextRepository: string, nextReference: string) => {
		patch({ image: joinImage(nextRepository, nextReference) });
	};
	return (
		<div className="flex flex-col gap-5">
			<LeaveGuard
				dirty={names.length > 0 && !saving}
				what={
					<>
						the settings of <InlineCode>{resource.name}</InlineCode>
					</>
				}
			/>
			{managed && <ManagedNotice />}
			{!canWrite && <Notice tone="lock">{NEEDS_WRITE}.</Notice>}
			<div className="grid grid-cols-1 items-start gap-8 md:grid-cols-[170px_minmax(0,1fr)]">
				<SettingsNav sections={NAV} />
				<div className="flex min-w-0 flex-col">
					<SettingsBlock id="set-schedule" title="Schedule" hint="When runs start.">
						<JobScheduleEditor
							key={generation}
							value={form}
							errors={errors}
							disabled={disabled}
							saved={base}
							nextMs={nextMs}
							nowMs={nowMs}
							onChange={patch}
						/>
					</SettingsBlock>
					<SettingsBlock id="set-source" title="Source" hint={sourceHint(source !== undefined, build, image, managed)}>
						{activeOrgId !== null && (
							<SourceSection
								noun="job"
								orgId={activeOrgId}
								workspaceId={resource.workspaceId}
								resourceId={resource.id}
								environmentId={environmentId}
								canWrite={canWrite}
								managed={managed}
							/>
						)}
						{droppedImageEdit && (
							<Notice tone="info">Your image change won't be saved, because this job builds from a repository.</Notice>
						)}
						{imageEditable && (
							<div className="grid grid-cols-[repeat(auto-fit,minmax(min(240px,100%),1fr))] gap-x-[18px] gap-y-3.5">
								<Field label="Repository" error={imageProblem}>
									<Input
										value={repository}
										className="font-mono"
										autoComplete="off"
										spellCheck={false}
										disabled={disabled}
										aria-invalid={imageProblem !== null}
										onChange={(e) => {
											setImage(e.target.value, reference);
										}}
									/>
								</Field>
								<Field label="Tag or digest">
									<Input
										value={reference}
										placeholder="latest"
										className="font-mono"
										autoComplete="off"
										spellCheck={false}
										disabled={disabled}
										onChange={(e) => {
											setImage(repository, e.target.value);
										}}
									/>
								</Field>
							</div>
						)}
					</SettingsBlock>
					<SettingsBlock
						id="set-command"
						title="Start command"
						hint="What each run executes. The run succeeds when it exits with code 0."
					>
						<StartCommandFields
							job
							defaults={imageEdited ? imageCheck.defaults : build}
							railpack={railpack}
							value={form}
							saved={base}
							errors={errors}
							disabled={disabled}
							onChange={patch}
						/>
					</SettingsBlock>
					<SettingsBlock id="set-env" title="Variables" hint="Available to every run.">
						<fieldset disabled={disabled} className="m-0 min-w-0 border-0 p-0">
							<EnvEditor
								env={env}
								rows={form.vars}
								onChange={(vars) => {
									patch({ vars });
								}}
							/>
						</fieldset>
					</SettingsBlock>
					<SettingsBlock id="set-size" title="Size" hint="Requests for each run's container.">
						{sizesDiffer && (
							<Notice tone="info">
								Regions run at different sizes.{!managed && " Choosing a size here sets it in every region."}
							</Notice>
						)}
						<div className="flex max-w-[520px] flex-col gap-3.5">
							<SizeFields value={form} sizes={sizeOptions(defaults.sizeLimits)} disabled={disabled} onChange={patch} />
						</div>
					</SettingsBlock>
					<SettingsBlock id="set-region" title="Regions" hint="Where runs start. Most jobs need one.">
						{regionsFailed && (
							<PartialError
								title="Couldn’t load the regions"
								detail="Region health is unavailable."
								error={regionsError}
								onRetry={regionsQuery.refetch}
							/>
						)}
						{held && <Notice tone="lock">One region while a volume is attached.</Notice>}
						<RegionFields
							healthUnknown={regionsQuery.isError}
							value={form}
							errors={errors}
							regions={regions}
							envName="this environment"
							disabled={disabled || held}
							onChange={patch}
						/>
					</SettingsBlock>
					<SettingsBlock id="set-volume" title="Volume">
						<VolumeEditor
							resource={resource}
							env={env}
							volume={volume}
							canWrite={canWrite}
							disabled={saving}
							tried={volumeTried}
							refusedFolder={volumeSave.refusedFolder}
							leftover={volumeSave.leftover}
							onEdit={setVolumeEdit}
							onGrow={setVolumeGrowth}
							onRemove={(next) => {
								setVolumeEdit(next);
								setVolumeGrowth(undefined);
							}}
						/>
					</SettingsBlock>
					<SettingsBlock id="set-limits" title="Retries and time limit" hint="How a run that fails or hangs ends.">
						<LimitFields
							value={form}
							errors={errors}
							defaultTimeout={jobDefaults?.timeoutSeconds}
							disabled={disabled}
							onChange={patch}
						/>
					</SettingsBlock>
					<SettingsBlock id="set-general" title="General">
						<div className="grid grid-cols-[repeat(auto-fit,minmax(min(240px,100%),1fr))] gap-x-[18px] gap-y-3.5">
							<Field
								label="Name"
								hint={
									<>
										Shown in the dashboard. <InlineCode>loco.yaml</InlineCode> does not set it.
									</>
								}
								error={nameProblem}
							>
								<Input
									value={form.name}
									disabled={!canWrite || saving}
									aria-invalid={nameProblem !== null}
									onChange={(e) => {
										patch({ name: e.target.value });
									}}
								/>
							</Field>
							<Field label="Description" hint="Shown under the name in lists.">
								<Input
									value={form.description}
									placeholder="No description"
									disabled={disabled}
									aria-describedby={managed ? MANAGED_NOTICE_ID : undefined}
									onChange={(e) => {
										patch({ description: e.target.value });
									}}
								/>
							</Field>
						</div>
					</SettingsBlock>
					<SettingsBlock id="set-danger" title="Danger zone">
						<DangerZone
							title={
								<>
									Delete <InlineCode>{resource.name}</InlineCode>
								</>
							}
							description={
								managed ? (
									<>
										Deleting here causes drift with <InlineCode>loco.yaml</InlineCode>.
									</>
								) : (
									"Removes it from every region, along with its run history."
								)
							}
							actionLabel="Delete resource"
							blockedReason={canDelete ? null : NEEDS_ADMIN}
							onAction={onDelete}
						/>
					</SettingsBlock>
					{error !== null && (
						<div className="py-4">
							<Notice tone="bad" title="Couldn't save the settings">
								{error}
							</Notice>
						</div>
					)}
					{changed.length > 0 && (
						<div className="py-4">
							<ChangedNotice name={resource.name} sections={changed} />
						</div>
					)}
					{names.length > 0 && canWrite && (
						<SaveBar
							count={names.length}
							names={names}
							saving={saving}
							disabledReason={blocked}
							onDiscard={() => {
								setVolumeEdit(undefined);
								setVolumeGrowth(undefined);
								setVolumeTried(false);
								clear();
								setGeneration((g) => g + 1);
								setError(null);
							}}
							onSave={() => void save()}
						/>
					)}
				</div>
			</div>
		</div>
	);
}
