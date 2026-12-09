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
import { useOrgWorkspace } from "@/context/ContextProvider";
import { NEEDS_ADMIN, NEEDS_WRITE } from "@/hooks/useMyScopes";
import { useTakenKeys } from "@/hooks/useTakenKeys";
import { configuredBucket } from "@/lib/bucket";
import { rulesFromSpec, rulesToSpec, rulesValid, sameRules, type RuleDraft } from "@/lib/bucket-expiry";
import { getErrorMessage } from "@/lib/error-handler";
import { resourceConfiguration } from "@/lib/resource-regions";
import { derivedSlugError, nameError } from "@/lib/slug";
import { toast } from "@/lib/toast";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { LeaveGuard } from "@/pages/resource/LeaveGuard";
import { SettingsNav } from "@/pages/resource/SettingsNav";
import { SettingsBlock } from "@/pages/resource/SettingsSections";

import { dayLabel } from "./bucket-page";
import { ExpiryRules } from "./ExpiryRules";

const NAV = [
	{ id: "set-expire", label: "Expire objects" },
	{ id: "set-region", label: "Region" },
	{ id: "set-general", label: "General" },
	{ id: "set-danger", label: "Danger zone" },
];

interface BucketForm {
	name: string;
	description: string;
	rules: RuleDraft[];
}

function baseline(resource: Resource, environmentId: string): BucketForm {
	return {
		name: resource.name,
		description: resource.description ?? "",
		rules: rulesFromSpec(configuredBucket(resource, environmentId)?.expiryRules ?? []),
	};
}

/** The settings of a bucket: its expiry rules, name and description save to the API; its region never changes. */
export function BucketSettingsView({
	resource,
	environmentId,
	keysCreatedAtMs,
	nowMs,
	canWrite,
	canDelete,
	onRotate,
	onDelete,
	onSaved,
}: {
	resource: Resource;
	environmentId: string;
	keysCreatedAtMs: number | undefined;
	nowMs: number;
	canWrite: boolean;
	canDelete: boolean;
	onRotate: () => void;
	onDelete: () => void;
	onSaved: () => Promise<void>;
}) {
	const { activeOrgId } = useOrgWorkspace();
	const pref = useTimePreferences();
	const taken = useTakenKeys(activeOrgId ?? "", resource.workspaceId, [], resource.id);
	const update = useMutation(updateResource);
	const base = baseline(resource, environmentId);
	const region = configuredBucket(resource, environmentId)?.region ?? "";
	const [edits, setEdits] = useState<Partial<BucketForm>>({});
	const [saving, setSaving] = useState(false);
	const [error, setError] = useState<string | null>(null);
	const form: BucketForm = { ...base, ...edits };
	const nameEdited = form.name.trim() !== base.name;
	const descriptionEdited = form.description.trim() !== base.description;
	const rulesEdited = !sameRules(form.rules, base.rules);
	const names = [
		...(nameEdited ? ["Name"] : []),
		...(descriptionEdited ? ["Description"] : []),
		...(rulesEdited ? ["Expire objects"] : []),
	];
	const nameProblem = nameEdited
		? (nameError(form.name.trim(), taken.names) ?? derivedSlugError(form.name.trim(), taken.slugs))
		: null;
	let blocked: string | null = null;
	if (nameEdited && !taken.ready) blocked = "Resource names must load before saving.";
	else if (nameProblem !== null || !rulesValid(form.rules)) blocked = "Fix the highlighted fields first.";

	// The one place the update request is built.
	const save = async () => {
		setSaving(true);
		setError(null);
		try {
			await update.mutateAsync({
				resourceId: resource.id,
				...(nameEdited ? { name: form.name.trim() } : {}),
				...(descriptionEdited ? { description: form.description.trim() } : {}),
				...(rulesEdited
					? {
							environmentId,
							revision: resourceConfiguration(resource, environmentId)?.revision ?? 0n,
							bucket: { region, expiryRules: rulesToSpec(form.rules) },
						}
					: {}),
			});
			await onSaved();
			toast.success("Saved");
			setEdits({});
		} catch (err) {
			setError(getErrorMessage(err, "Couldn't save the settings"));
		} finally {
			setSaving(false);
		}
	};

	const disabled = !canWrite || saving;
	const patch = (change: Partial<BucketForm>) => {
		setEdits((current) => ({ ...current, ...change }));
	};
	const rotated =
		keysCreatedAtMs === undefined ? "" : ` Last rotated ${dayLabel(keysCreatedAtMs, nowMs, pref, "today")}.`;
	return (
		<div className="flex flex-col gap-5">
			<LeaveGuard dirty={names.length > 0 && !saving} resourceName={resource.name} />
			{!canWrite && <Notice tone="lock">{NEEDS_WRITE}.</Notice>}
			<div className="grid grid-cols-1 items-start gap-8 md:grid-cols-[170px_minmax(0,1fr)]">
				<SettingsNav sections={NAV} />
				<div className="flex min-w-0 flex-col">
					<SettingsBlock
						id="set-expire"
						title="Expire objects"
						hint="Delete objects a set number of days after they were written. Each rule covers one folder, or every object when the folder is empty. Where rules overlap, the shorter one wins."
					>
						<ExpiryRules
							rules={form.rules}
							hints
							disabled={disabled}
							empty="No rules. Objects stay until something deletes them."
							onChange={(rules) => {
								patch({ rules });
							}}
						/>
					</SettingsBlock>
					<SettingsBlock
						id="set-region"
						title="Region"
						hint="Objects are stored in one region. A bucket can't move; make a new one and copy objects across."
					>
						<span className="w-fit rounded-control px-2 py-1 font-mono text-[12.5px] shadow-[inset_0_0_0_1px_var(--line2)]">
							{region}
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
						<div className="flex flex-col gap-3">
							<DangerZone
								title="Rotate keys"
								description={`Makes a new key pair. Resources that use the bucket get it on their next deploy; the old pair stops working after 24 hours.${rotated}`}
								actionLabel="Rotate keys"
								blockedReason={canWrite ? null : NEEDS_WRITE}
								onAction={onRotate}
							/>
							<DangerZone
								title={
									<>
										Delete <InlineCode>{resource.name}</InlineCode>
									</>
								}
								description="Deletes the bucket and its objects."
								actionLabel="Delete resource"
								blockedReason={canDelete ? null : NEEDS_ADMIN}
								onAction={onDelete}
							/>
						</div>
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
			</div>
		</div>
	);
}
