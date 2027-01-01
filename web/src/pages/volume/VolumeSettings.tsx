import { useMutation } from "@connectrpc/connect-query";
import { useState } from "react";
import { updateResource } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";

import { DangerZone } from "@/components/design/DangerZone";
import { Field } from "@/components/design/Field";
import { InlineCode } from "@/components/design/InlineCode";
import { Input } from "@/components/design/Input";
import { Notice } from "@/components/design/Notice";
import { SaveBar } from "@/components/design/SaveBar";
import { useFieldEdits } from "@/hooks/useFieldEdits";
import { NEEDS_ADMIN, NEEDS_WRITE } from "@/hooks/useMyScopes";
import { useTakenKeys } from "@/hooks/useTakenKeys";
import { useVolumeRetention } from "@/hooks/useVolumeRetention";
import { getErrorMessage } from "@/lib/error-handler";
import { isRevisionConflict } from "@/lib/github-source";
import { resourceConfiguration } from "@/lib/resource-regions";
import { derivedSlugError, nameError } from "@/lib/slug";
import { toast } from "@/lib/toast";
import { configuredVolume, sizeError, sizeLabel, volumeState, volumeFreeSteps } from "@/lib/volume";
import { ChangedNotice } from "@/pages/resource/ChangedNotice";
import { LeaveGuard } from "@/pages/resource/LeaveGuard";
import { SettingsNav } from "@/pages/resource/SettingsNav";
import { SettingsBlock } from "@/pages/resource/SettingsSections";

import type { VolumeDeletion } from "./DeleteVolumeDialog";
import { VolumeSizeInput } from "./VolumeFields";

const NAV = [
	{ id: "set-size", label: "Size" },
	{ id: "set-region", label: "Region" },
	{ id: "set-general", label: "General" },
	{ id: "set-danger", label: "Danger zone" },
];

interface VolumeForm {
	name: string;
	description: string;
	size: string;
}

/** The section that shows each field. */
const SECTIONS: Record<keyof VolumeForm, string> = {
	name: "General",
	description: "General",
	size: "Size",
};

/** The settings of a volume: its size, name and description; its region never changes. */
export function VolumeSettingsView({
	resource,
	environmentId,
	canWrite,
	canDelete,
	deletion,
	onDelete,
	onSaved,
}: {
	resource: Resource;
	environmentId: string;
	canWrite: boolean;
	canDelete: boolean;
	deletion: VolumeDeletion;
	onDelete: () => void;
	onSaved: () => Promise<void>;
}) {
	const taken = useTakenKeys(resource.workspaceId, [], [], resource.id);
	const update = useMutation(updateResource);
	const retention = useVolumeRetention();
	const spec = configuredVolume(resource, environmentId);
	const state = volumeState(resource, environmentId);
	const savedSize = spec?.sizeGib ?? 0;
	const base: VolumeForm = {
		name: resource.name,
		description: resource.description ?? "",
		size: savedSize.toString(),
	};
	const { form, patch, clear, changed, yieldConflicts } = useFieldEdits(base, SECTIONS);
	const [saving, setSaving] = useState(false);
	const [error, setError] = useState<string | null>(null);
	const nameEdited = form.name.trim() !== base.name;
	const descriptionEdited = form.description.trim() !== base.description;
	const sizeEdited = form.size !== base.size;
	const names = [
		...(sizeEdited ? ["Size"] : []),
		...(nameEdited ? ["Name"] : []),
		...(descriptionEdited ? ["Description"] : []),
	];
	const nameProblem = nameEdited
		? (nameError(form.name.trim(), taken.names) ?? derivedSlugError(form.name.trim(), taken.slugs))
		: null;
	const sizeProblem = sizeEdited ? sizeError(form.size, state?.minSizeGib) : null;
	let blocked: string | null = null;
	if (nameEdited && !taken.ready) blocked = "Resource names must load before saving.";
	else if (nameProblem !== null || sizeProblem !== null) blocked = "Fix the highlighted fields first.";

	// The one place the update request is built.
	const save = async () => {
		setError(null);
		if (yieldConflicts()) return;
		setSaving(true);
		try {
			await update.mutateAsync({
				resourceId: resource.id,
				...(nameEdited ? { name: form.name.trim() } : {}),
				...(descriptionEdited ? { description: form.description.trim() } : {}),
				...(sizeEdited
					? {
							environmentId,
							revision: resourceConfiguration(resource, environmentId)?.revision ?? 0n,
							volumeSizeGib: Number(form.size),
						}
					: {}),
			});
			await onSaved();
			toast.success("Saved");
			clear();
		} catch (err) {
			if (isRevisionConflict(err)) await onSaved();
			const message = getErrorMessage(err, "Couldn't save the settings");
			setError(message);
			toast.error(message);
		} finally {
			setSaving(false);
		}
	};

	const disabled = !canWrite || saving;
	const deleting = state?.deleteAfter !== undefined;
	const user = state?.usedBy;
	let sizeHint = "A disk can grow, and never shrinks.";
	if (state !== undefined && state.minSizeGib < savedSize)
		sizeHint = `The disk hasn't taken this size yet. You can go back to as little as ${sizeLabel(state.minSizeGib)}.`;
	if (deleting) sizeHint = "Restore the volume to change its size.";
	let deleteBlocked: string | null = null;
	if (!canDelete) deleteBlocked = NEEDS_ADMIN;
	else if (user?.detached === true)
		deleteBlocked = `${user.resourceName} still runs a version with this volume. To free it, ${volumeFreeSteps(user.resourceType)}.`;
	else if (user !== undefined) deleteBlocked = `${user.resourceName} uses this volume. Detach it first.`;
	let deleteNote = `You can restore a deleted volume for ${retention ?? "a limited time"}.`;
	if (deletion === "now") deleteNote = "Delete the volume and its files right away. This can't be undone.";
	const deleteInUse = !deleting && user !== undefined ? deleteBlocked : null;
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
			{!canWrite && <Notice tone="lock">{NEEDS_WRITE}.</Notice>}
			<div className="grid grid-cols-1 items-start gap-8 md:grid-cols-[170px_minmax(0,1fr)]">
				<SettingsNav sections={NAV} />
				<div className="flex min-w-0 flex-col">
					<SettingsBlock id="set-size" title="Size" hint={sizeHint}>
						<VolumeSizeInput
							value={form.size}
							hideLabel
							error={sizeProblem}
							region={undefined}
							disabled={disabled || deleting}
							onChange={(size) => {
								patch({ size });
							}}
						/>
					</SettingsBlock>
					<SettingsBlock
						id="set-region"
						title="Region"
						hint="Files are stored in this region. It can't be changed after the volume is created."
					>
						<span className="w-fit rounded-control px-2 py-1 font-mono text-[12.5px] shadow-[inset_0_0_0_1px_var(--line2)]">
							{spec?.region}
						</span>
					</SettingsBlock>
					<SettingsBlock id="set-general" title="General">
						<div className="grid grid-cols-[repeat(auto-fit,minmax(min(240px,100%),1fr))] gap-x-[18px] gap-y-3.5">
							<Field label="Name" hint="Shown in the dashboard." error={nameProblem}>
								<Input
									value={form.name}
									disabled={disabled}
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
							description={deleteInUse ?? deleteNote}
							actionLabel={deleting ? "Delete now" : "Delete volume"}
							blockedReason={deleteBlocked}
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
								clear();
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
