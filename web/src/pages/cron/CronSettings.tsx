import { useMutation, useQuery, useTransport } from "@connectrpc/connect-query";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import { createDeployment } from "@gen/loco/deployment/v1/deployment-DeploymentService_connectquery";
import type { CronDeploymentSpec } from "@gen/loco/deployment/v1/deployment_pb";
import { listRegions, updateResource } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { CronSpec, Resource } from "@gen/loco/resource/v1/resource_pb";

import { DangerZone } from "@/components/design/DangerZone";
import { EmptyState } from "@/components/design/EmptyState";
import { Field } from "@/components/design/Field";
import { InlineCode } from "@/components/design/InlineCode";
import { Input } from "@/components/design/Input";
import { Notice } from "@/components/design/Notice";
import { SaveBar } from "@/components/design/SaveBar";
import { Skeleton } from "@/components/design/Skeleton";
import { resolveDraftImage, useImageCheck } from "@/hooks/useImageCheck";
import { NEEDS_ADMIN, NEEDS_WRITE } from "@/hooks/useMyScopes";
import { cronSettingsErrors, type CronSettings } from "@/lib/cron-form";
import { getErrorMessage } from "@/lib/error-handler";
import { commandEntries, commandText, envVars, imageError, type EnvRow } from "@/lib/new-resource";
import { sizeOptions } from "@/lib/sizing";
import { toast } from "@/lib/toast";
import { CronSettingsFields } from "@/pages/resources/CronSettingsFields";
import { EnvSection } from "@/pages/resources/NewService";
import { SettingsBlock } from "@/pages/resource/SettingsSections";

interface CronForm extends CronSettings {
	name: string;
	description: string;
	image: string;
	vars: EnvRow[];
}

function varRows(env: Record<string, string>): EnvRow[] {
	return Object.entries(env)
		.toSorted(([a], [b]) => a.localeCompare(b))
		.map(([key, value]) => ({ id: key, key, value }));
}

/** What the form shows before any edit: the configuration, else the version running. */
function baseline(
	resource: Resource,
	config: CronSpec | undefined,
	version: CronDeploymentSpec | undefined,
	image: string,
): CronForm {
	const size = Object.values(config?.regions ?? {})[0] ?? Object.values(version?.regions ?? {})[0];
	const regions = Object.entries(config?.regions ?? {})
		.filter(([, target]) => target.enabled)
		.map(([name]) => name);
	return {
		name: resource.name,
		description: resource.description ?? "",
		image,
		schedule: config?.schedule ?? version?.schedule ?? "",
		timeZone: config?.timeZone ?? version?.timeZone ?? "",
		regions: regions.length > 0 ? regions.toSorted() : Object.keys(version?.regions ?? {}).toSorted(),
		cpu: size?.cpu ?? "",
		memory: size?.memory ?? "",
		command: commandText(version?.command ?? []),
		args: commandText(version?.args ?? []),
		retries: (config?.retries ?? version?.retries ?? 0).toString(),
		timeoutSeconds: (config?.timeoutSeconds ?? version?.timeoutSeconds ?? 0).toString(),
		vars: varRows(version?.env ?? {}),
	};
}

const SPEC_KEYS = [
	"image",
	"schedule",
	"timeZone",
	"regions",
	"cpu",
	"memory",
	"command",
	"args",
	"retries",
	"timeoutSeconds",
] as const;

function sameVars(a: readonly EnvRow[], b: readonly EnvRow[]): boolean {
	return JSON.stringify(envVars([...a])) === JSON.stringify(envVars([...b]));
}

/** The labels of the fields that differ from the baseline, in form order. */
export function changedFields(form: CronForm, base: CronForm): string[] {
	const names: string[] = [];
	if (form.name !== base.name) names.push("name");
	if (form.description !== base.description) names.push("description");
	for (const key of SPEC_KEYS) if (JSON.stringify(form[key]) !== JSON.stringify(base[key])) names.push(key);
	if (!sameVars(form.vars, base.vars)) names.push("variables");
	return names;
}

/** The settings of a cron job; a change to its schedule, size or command deploys a new version. */
export function CronSettingsView({
	resource,
	environmentId,
	config,
	version,
	image,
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
	canWrite: boolean;
	canDelete: boolean;
	onDelete: () => void;
	onSaved: () => Promise<void>;
}) {
	const transport = useTransport();
	const queryClient = useQueryClient();
	const configQuery = useQuery(getConfig, {});
	const regionsQuery = useQuery(listRegions, { environmentId });
	const update = useMutation(updateResource);
	const deploy = useMutation(createDeployment);
	const base = baseline(resource, config, version, image);
	const [edits, setEdits] = useState<Partial<CronForm>>({});
	const [varsOpen, setVarsOpen] = useState(false);
	const [saving, setSaving] = useState(false);
	const [error, setError] = useState<string | null>(null);
	const form: CronForm = { ...base, ...edits };
	const imageCheck = useImageCheck(resource.workspaceId, form.image);
	const names = changedFields(form, base);
	const errors = cronSettingsErrors(form);
	const imageProblem = imageError(form.image) ?? imageCheck.error;
	const blocked = Object.keys(errors).length > 0 || imageProblem !== null ? "Fix the highlighted fields first." : null;
	const defaults = configQuery.data;
	const regions = regionsQuery.data?.regions;

	if (configQuery.error !== null || regionsQuery.error !== null) {
		return (
			<EmptyState title="Couldn't load the settings">
				{getErrorMessage(configQuery.error ?? regionsQuery.error, "Failed to load")}
			</EmptyState>
		);
	}
	if (defaults === undefined || regions === undefined) {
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
		try {
			if (form.name !== base.name || form.description !== base.description) {
				await update.mutateAsync({
					resourceId: resource.id,
					...(form.name === base.name ? {} : { name: form.name.trim() }),
					...(form.description === base.description ? {} : { description: form.description.trim() }),
				});
			}
			if (names.some((n) => n !== "name" && n !== "description")) {
				const resolved = await resolveDraftImage(queryClient, transport, resource.workspaceId, form.image);
				const size = { cpu: form.cpu.trim(), memory: form.memory.trim() };
				await deploy.mutateAsync({
					resourceId: resource.id,
					environmentId,
					regions: form.regions,
					spec: {
						spec: {
							case: "cron",
							value: {
								build: { type: "image", image: resolved.image },
								regions: Object.fromEntries(form.regions.map((r) => [r, size])),
								env: Object.fromEntries(envVars(form.vars)),
								command: commandEntries(form.command),
								args: commandEntries(form.args),
								schedule: form.schedule.trim(),
								timeZone: form.timeZone.trim(),
								timeoutSeconds: Number(form.timeoutSeconds),
								retries: Number(form.retries),
							},
						},
					},
				});
			}
			toast.success("Saved");
			setEdits({});
			await onSaved();
		} catch (err) {
			setError(getErrorMessage(err, "Couldn't save the settings"));
		} finally {
			setSaving(false);
		}
	};

	const disabled = !canWrite || saving;
	return (
		<div className="flex flex-col gap-0 rounded-card bg-panel px-5 py-5">
			{!canWrite && (
				<div className="pb-4">
					<Notice tone="lock">{NEEDS_WRITE}.</Notice>
				</div>
			)}
			<SettingsBlock id="set-general" title="General">
				<div className="grid grid-cols-2 gap-x-[18px] gap-y-3.5 max-sm:grid-cols-1">
					<Field label="Name" hint="Shown in the dashboard.">
						<Input
							value={form.name}
							disabled={disabled}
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
				<Field label="Container image" error={imageProblem}>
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
			<SettingsBlock id="set-run" title="Schedule and runs" hint="Saving these deploys a new version of the cron job.">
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
				<EnvSection
					rows={form.vars}
					open={varsOpen}
					onOpenChange={setVarsOpen}
					onChange={(vars) => {
						setEdits((c) => ({ ...c, vars }));
					}}
				/>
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
