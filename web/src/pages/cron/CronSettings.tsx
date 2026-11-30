import { callUnaryMethod, useMutation, useQuery, useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import { createDeployment } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import type { BuildSource, CronDeploymentSpec } from "@gen/loco/deployment/v1/deployment_pb";
import {
	getResource,
	getResourceEnv,
	listRegions,
	updateResource,
} from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { CronSpec, Resource } from "@gen/loco/resource/v1/resource_pb";

import { DangerZone } from "@/components/design/DangerZone";
import { EmptyState } from "@/components/design/EmptyState";
import { Field } from "@/components/design/Field";
import { InlineCode } from "@/components/design/InlineCode";
import { Input } from "@/components/design/Input";
import { Notice } from "@/components/design/Notice";
import { SaveBar } from "@/components/design/SaveBar";
import { Skeleton } from "@/components/design/Skeleton";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useEnvironments } from "@/hooks/useEnvironment";
import { resolveDraftImage, useImageCheck } from "@/hooks/useImageCheck";
import { NEEDS_ADMIN, NEEDS_WRITE } from "@/hooks/useMyScopes";
import { useTakenKeys } from "@/hooks/useTakenKeys";
import {
	cronDeploymentSpec,
	cronSavePlan,
	cronSettingsErrors,
	mergeVars,
	regionSizes,
	type CronCreateForm,
	type CronSize,
} from "@/lib/cron-form";
import { getErrorMessage } from "@/lib/error-handler";
import { commandText, envError, envVars, imageError, type EnvRow } from "@/lib/new-resource";
import { resourceConfiguration } from "@/lib/resource-regions";
import { sizeOptions } from "@/lib/sizing";
import { derivedSlugError, nameError } from "@/lib/slug";
import { toast } from "@/lib/toast";
import { LeaveGuard } from "@/pages/resource/LeaveGuard";
import { SettingsBlock } from "@/pages/resource/SettingsSections";
import { CronSettingsFields } from "@/pages/resources/CronSettingsFields";
import { EnvSection } from "@/pages/resources/NewService";

interface CronSettingsForm extends CronCreateForm {
	description: string;
}

const SETTINGS_KEYS = ["schedule", "timeZone", "regions", "cpu", "memory", "retries", "timeoutSeconds"] as const;
const CONTAINER_KEYS = ["image", "command", "args"] as const;

function varRows(env: Record<string, string>): EnvRow[] {
	return Object.entries(env)
		.toSorted(([a], [b]) => a.localeCompare(b))
		.map(([key, value]) => ({ id: key, key, value }));
}

function sizesOf(config: CronSpec | undefined, version: CronDeploymentSpec | undefined): Record<string, CronSize> {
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
	config: CronSpec | undefined,
	version: CronDeploymentSpec | undefined,
	image: string,
): CronSettingsForm {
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
		command: commandText(version?.command ?? []),
		args: commandText(version?.args ?? []),
		retries: (config?.retries ?? version?.retries ?? 0).toString(),
		timeoutSeconds: (config?.timeoutSeconds ?? version?.timeoutSeconds ?? 0).toString(),
		vars: varRows(version?.env ?? {}),
	};
}

function sameVars(a: readonly EnvRow[], b: readonly EnvRow[]): boolean {
	return JSON.stringify(envVars([...a])) === JSON.stringify(envVars([...b]));
}

function differs<K extends keyof CronSettingsForm>(form: CronSettingsForm, base: CronSettingsForm, keys: readonly K[]) {
	return keys.filter((key) => JSON.stringify(form[key]) !== JSON.stringify(base[key]));
}

/** The settings of a cron job; schedule, size and region changes save to its configuration, and a changed image, command or variable deploys a new version. */
export function CronSettingsView({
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
}: {
	resource: Resource;
	environmentId: string;
	config: CronSpec | undefined;
	version: CronDeploymentSpec | undefined;
	image: string;
	/** The build the running version came from. */
	build: BuildSource | undefined;
	canWrite: boolean;
	canDelete: boolean;
	onDelete: () => void;
	onSaved: () => Promise<void>;
}) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const { activeOrgId } = useOrgWorkspace();
	const { environments } = useEnvironments();
	const env = environments.find((candidate) => candidate.id === environmentId);
	const taken = useTakenKeys(activeOrgId ?? "", resource.workspaceId, [], resource.id);
	const configQuery = useQuery(getConfig, {});
	// Listing regions needs workspace read; without it the form still edits the regions the job has.
	const regionsQuery = useQuery(listRegions, { environmentId });
	const update = useMutation(updateResource);
	const deploy = useMutation(createDeployment);
	const base = baseline(resource, config, version, image);
	const [edits, setEdits] = useState<Partial<CronSettingsForm>>({});
	const [varsOpen, setVarsOpen] = useState(false);
	const [saving, setSaving] = useState(false);
	const [error, setError] = useState<string | null>(null);
	const form: CronSettingsForm = { ...base, ...edits };
	const imageEdited = form.image !== base.image;
	const imageCheck = useImageCheck(resource.workspaceId, imageEdited ? form.image : "");
	const nameEdited = form.name.trim() !== base.name;
	const descriptionEdited = form.description !== base.description;
	const settingsChanges = differs(form, base, SETTINGS_KEYS);
	const containerChanges = differs(form, base, CONTAINER_KEYS);
	const varsChanged = !sameVars(form.vars, base.vars);
	const names = [
		...(nameEdited ? ["name"] : []),
		...(descriptionEdited ? ["description"] : []),
		...settingsChanges,
		...containerChanges,
		...(varsChanged ? ["variables"] : []),
	];
	const cronDefaults = configQuery.data?.cronDefaults;
	const errors = cronDefaults === undefined ? {} : cronSettingsErrors(form, cronDefaults);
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
	if (nameEdited && !taken.ready) blocked = "Resource names must load before saving.";
	else if (problems.some(Boolean)) blocked = "Fix the highlighted fields first.";
	const defaults = configQuery.data;
	const regions = regionsQuery.data?.regions ?? [];
	const existing = sizesOf(config, version);
	const sizesDiffer = new Set(Object.values(existing).map((s) => `${s.cpu}/${s.memory}`)).size > 1;

	if (env === undefined)
		return <EmptyState title="No environment">This cron job has no environment to configure.</EmptyState>;
	if (configQuery.error !== null) {
		return (
			<EmptyState title="Couldn't load the settings">{getErrorMessage(configQuery.error, "Failed to load")}</EmptyState>
		);
	}
	if (defaults === undefined || regionsQuery.isPending) {
		return (
			<div role="status" aria-label="Loading settings" className="flex flex-col gap-3">
				<Skeleton className="h-14 w-full" />
				<Skeleton className="h-40 w-full" />
			</div>
		);
	}

	const save = async () => {
		setSaving(true);
		setError(null);
		let deployed = false;
		try {
			const plan = cronSavePlan({
				metadata: nameEdited || descriptionEdited,
				settings: settingsChanges.length > 0,
				container: containerChanges.length > 0 || varsChanged,
				regionsRemoved: base.regions.some((region) => !form.regions.includes(region)),
			});
			const sizes = regionSizes(form, existing, settingsChanges.includes("cpu") || settingsChanges.includes("memory"));
			if (plan.deploy) {
				const fresh = await callUnaryMethod(transport, getResourceEnv, { resourceId: resource.id, environmentId });
				const source =
					imageEdited || build === undefined
						? {
								type: "image",
								image: (await resolveDraftImage(queryClient, transport, resource.workspaceId, form.image)).image,
							}
						: build;
				await deploy.mutateAsync({
					resourceId: resource.id,
					environmentId,
					regions: form.regions,
					spec: {
						spec: {
							case: "cron",
							value: {
								...cronDeploymentSpec(form, source, mergeVars(fresh.env, base.vars, form.vars), sizes),
								...(form.command === base.command ? { command: version?.command ?? [] } : {}),
								...(form.args === base.args ? { args: version?.args ?? [] } : {}),
							},
						},
					},
				});
				deployed = true;
				await onSaved();
			}
			if (plan.update) {
				const latest = deployed
					? await callUnaryMethod(transport, getResource, { key: { case: "resourceId", value: resource.id } })
					: undefined;
				const current = latest?.resource ?? resource;
				await update.mutateAsync({
					resourceId: resource.id,
					...(nameEdited ? { name: form.name.trim() } : {}),
					...(descriptionEdited ? { description: form.description.trim() } : {}),
					...(plan.configure
						? {
								environmentId,
								revision: resourceConfiguration(current, environmentId)?.revision ?? 0n,
								cron: {
									...(config === undefined ? {} : { paused: config.paused, observability: config.observability }),
									schedule: form.schedule.trim(),
									timeZone: form.timeZone.trim(),
									timeoutSeconds: Number(form.timeoutSeconds),
									retries: Number(form.retries),
									regions: Object.fromEntries(
										Object.entries(sizes).map(([region, size]) => [region, { enabled: true, ...size }]),
									),
								},
							}
						: {}),
				});
				await onSaved();
			}
			toast.success("Saved");
			setEdits({});
		} catch (err) {
			const message = getErrorMessage(err, "Couldn't save the settings");
			setError(deployed ? `The new version deployed, but the other settings did not save. ${message}` : message);
		} finally {
			setSaving(false);
		}
	};

	const disabled = !canWrite || saving;
	return (
		<div className="flex flex-col gap-0 rounded-card bg-panel px-5 py-5">
			<LeaveGuard dirty={names.length > 0 && !saving} resourceName={resource.name} />
			{!canWrite && (
				<div className="pb-4">
					<Notice tone="lock">{NEEDS_WRITE}.</Notice>
				</div>
			)}
			<SettingsBlock id="set-general" title="General">
				<div className="grid grid-cols-2 gap-x-[18px] gap-y-3.5 max-sm:grid-cols-1">
					<Field label="Name" hint="Shown in the dashboard." error={nameProblem}>
						<Input
							value={form.name}
							disabled={disabled}
							aria-invalid={nameProblem !== null}
							onChange={(e) => {
								setEdits((c) => ({ ...c, name: e.target.value }));
							}}
						/>
					</Field>
					<Field label="Description" hint="Shown under the name in lists.">
						<Input
							value={form.description}
							placeholder="No description"
							disabled={disabled}
							onChange={(e) => {
								setEdits((c) => ({ ...c, description: e.target.value }));
							}}
						/>
					</Field>
				</div>
			</SettingsBlock>
			<SettingsBlock id="set-image" title="Image">
				<Field label="Container image" hint="Saving a new image deploys a new version." error={imageProblem}>
					<Input
						value={form.image}
						className="font-mono"
						autoComplete="off"
						spellCheck={false}
						disabled={disabled}
						aria-invalid={imageProblem !== null}
						onChange={(e) => {
							setEdits((c) => ({ ...c, image: e.target.value }));
						}}
					/>
				</Field>
			</SettingsBlock>
			<SettingsBlock id="set-run" title="Schedule and runs">
				{sizesDiffer && (
					<Notice tone="info">Regions run at different sizes. Choosing a size here sets it in every region.</Notice>
				)}
				<CronSettingsFields
					value={form}
					errors={errors}
					regions={regions}
					envName="this environment"
					sizes={sizeOptions(defaults.sizeLimits)}
					disabled={disabled}
					onChange={(patch) => {
						setEdits((c) => ({ ...c, ...patch }));
					}}
				/>
			</SettingsBlock>
			<SettingsBlock id="set-env" title="Variables">
				<fieldset disabled={disabled} className="m-0 min-w-0 border-0 p-0">
					<EnvSection
						env={env}
						rows={form.vars}
						open={varsOpen}
						onOpenChange={setVarsOpen}
						onChange={(vars) => {
							setEdits((c) => ({ ...c, vars }));
						}}
					/>
				</fieldset>
			</SettingsBlock>
			<SettingsBlock id="set-danger" title="Danger zone">
				<DangerZone
					title={
						<>
							Delete <InlineCode>{resource.name}</InlineCode>
						</>
					}
					description="Removes it from every region, along with its run history."
					actionLabel="Delete resource"
					blockedReason={canDelete ? null : NEEDS_ADMIN}
					onAction={onDelete}
				/>
			</SettingsBlock>
			{error !== null && (
				<div className="pt-4">
					<Notice tone="bad" title="Couldn't save the settings">
						{error}
					</Notice>
				</div>
			)}
			{names.length > 0 && canWrite && (
				<SaveBar
					count={names.length}
					names={names}
					saving={saving}
					disabledReason={blocked}
					onDiscard={() => {
						setEdits({});
						setError(null);
					}}
					onSave={() => void save()}
				/>
			)}
		</div>
	);
}
