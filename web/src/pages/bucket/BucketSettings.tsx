import { useMutation, useQuery } from "@connectrpc/connect-query";
import { useState } from "react";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import { updateResource } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";

import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { DangerZone } from "@/components/design/DangerZone";
import { Field } from "@/components/design/Field";
import { InlineCode } from "@/components/design/InlineCode";
import { Input } from "@/components/design/Input";
import { Notice } from "@/components/design/Notice";
import { SaveBar } from "@/components/design/SaveBar";
import { useFieldEdits } from "@/hooks/useFieldEdits";
import { NEEDS_ADMIN, NEEDS_WRITE } from "@/hooks/useMyScopes";
import { useTakenKeys } from "@/hooks/useTakenKeys";
import { BUCKET_DELETE_TEXT, configuredBucket } from "@/lib/bucket";
import { corsDraft, corsMissesOrigin, corsToSpec, corsValid, sameCors, type CorsDraft } from "@/lib/bucket-cors";
import { deletesSooner, rulesFromSpec, rulesToSpec, rulesValid, sameRules, type RuleDraft } from "@/lib/bucket-expiry";
import { getErrorMessage } from "@/lib/error-handler";
import { isRevisionConflict } from "@/lib/github-source";
import { resourceConfiguration } from "@/lib/resource-regions";
import { derivedSlugError, nameError } from "@/lib/slug";
import { toast } from "@/lib/toast";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { ChangedNotice } from "@/pages/resource/ChangedNotice";
import { LeaveGuard } from "@/pages/resource/LeaveGuard";
import { SettingsNav } from "@/pages/resource/SettingsNav";
import { SettingsBlock } from "@/pages/resource/SettingsSections";

import { dayLabel } from "./bucket-page";
import { CorsRules } from "./CorsRules";
import { ExpiryRules } from "./ExpiryRules";

const NAV = [
	{ id: "set-expire", label: "Expire objects" },
	{ id: "set-cors", label: "Browser access" },
	{ id: "set-region", label: "Region" },
	{ id: "set-general", label: "General" },
	{ id: "set-danger", label: "Danger zone" },
];

interface BucketForm {
	name: string;
	description: string;
	rules: RuleDraft[];
	cors: CorsDraft[];
}

/** The section that shows each field. */
const SECTIONS: Record<keyof BucketForm, string> = {
	name: "General",
	description: "General",
	rules: "Expire objects",
	cors: "Browser access",
};

function baseline(resource: Resource, environmentId: string): BucketForm {
	const bucket = configuredBucket(resource, environmentId);
	return {
		name: resource.name,
		description: resource.description ?? "",
		rules: rulesFromSpec(bucket?.expiryRules ?? []),
		cors: (bucket?.corsRules ?? []).map((rule, index) => corsDraft(rule, String(index))),
	};
}

/** The settings of a bucket: its expiry rules, CORS rules, name and description save to the API; its region never changes. */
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
	const pref = useTimePreferences();
	const taken = useTakenKeys(resource.workspaceId, [], [], resource.id);
	const update = useMutation(updateResource);
	const corsDefaults = useQuery(getConfig, {}).data?.bucketCorsDefaults;
	const [confirming, setConfirming] = useState(false);
	const base = baseline(resource, environmentId);
	const region = configuredBucket(resource, environmentId)?.region ?? "";
	const { form, conflicts, patch, drop, clear } = useFieldEdits(base);
	const [changed, setChanged] = useState<readonly string[]>([]);
	const [saving, setSaving] = useState(false);
	const [error, setError] = useState<string | null>(null);
	const nameEdited = form.name.trim() !== base.name;
	const descriptionEdited = form.description.trim() !== base.description;
	const rulesEdited = !sameRules(form.rules, base.rules);
	const corsEdited = !sameCors(form.cors, base.cors);
	const names = [
		...(nameEdited ? ["Name"] : []),
		...(descriptionEdited ? ["Description"] : []),
		...(rulesEdited ? ["Expire objects"] : []),
		...(corsEdited ? ["Browser access"] : []),
	];
	const nameProblem = nameEdited
		? (nameError(form.name.trim(), taken.names) ?? derivedSlugError(form.name.trim(), taken.slugs))
		: null;
	const rulesProblem = rulesValid(form.rules) ? null : "rules";
	const corsProblem = corsValid(form.cors) ? null : "cors";
	const problems = [nameProblem, rulesProblem, corsProblem];
	let blocked: string | null = null;
	if (nameEdited && !taken.ready) blocked = "Resource names must load before saving.";
	else if (corsMissesOrigin(form.cors)) blocked = "Enter an origin for each CORS rule, or remove the rule.";
	else if (problems.some((problem) => problem !== null)) blocked = "Fix the highlighted fields first.";

	const deletions =
		rulesEdited && rulesProblem === null
			? deletesSooner(configuredBucket(resource, environmentId)?.expiryRules ?? [], form.rules)
			: [];

	// The one place the update request is built.
	const save = async () => {
		setConfirming(false);
		setSaving(true);
		setError(null);
		setChanged([]);
		try {
			await update.mutateAsync({
				resourceId: resource.id,
				...(nameEdited ? { name: form.name.trim() } : {}),
				...(descriptionEdited ? { description: form.description.trim() } : {}),
				...(rulesEdited || corsEdited
					? { environmentId, revision: resourceConfiguration(resource, environmentId)?.revision ?? 0n }
					: {}),
				...(rulesEdited ? { bucketExpiryRules: { rules: rulesToSpec(form.rules) } } : {}),
				...(corsEdited ? { bucketCorsRules: { rules: corsToSpec(form.cors) } } : {}),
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
	const rotated =
		keysCreatedAtMs === undefined ? "" : ` Last rotated ${dayLabel(keysCreatedAtMs, nowMs, pref, "today")}.`;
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
					<SettingsBlock
						id="set-expire"
						title="Expire objects"
						hint="Delete objects a set number of days after they were written. Each rule covers one folder, or the whole bucket when the folder is empty. If rules overlap, the one with fewer days applies."
					>
						<ExpiryRules
							rules={form.rules}
							disabled={disabled}
							empty="No rules. Objects are kept until you delete them."
							onChange={(rules) => {
								patch({ rules });
							}}
						/>
					</SettingsBlock>
					<SettingsBlock
						id="set-cors"
						title="Browser access"
						hint="Choose which websites may upload and read objects from the browser (CORS). Each request still needs the bucket's keys or a signed link."
					>
						<CorsRules
							rules={form.cors}
							defaults={corsDefaults}
							disabled={disabled}
							onChange={(cors) => {
								patch({ cors });
							}}
						/>
					</SettingsBlock>
					<SettingsBlock
						id="set-region"
						title="Region"
						hint="Objects are stored in this region. It can't be changed after the bucket is created."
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
								description={`Creates new access keys. Services and jobs that use this bucket get them on their next deploy. The old keys stop working after 24 hours.${rotated}`}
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
								description={BUCKET_DELETE_TEXT}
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
					{changed.length > 0 && (
						<div className="pt-4">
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
								setChanged([]);
							}}
							onSave={() => {
								if (conflicts.length > 0) {
									setError(null);
									setChanged([...new Set(conflicts.map((key) => SECTIONS[key]))]);
									drop(conflicts);
								} else if (deletions.length > 0) setConfirming(true);
								else void save();
							}}
						/>
					)}
					<ConfirmDialog
						open={confirming}
						title="Delete objects sooner?"
						description="These changes delete objects that exist now. Deleted objects cannot be recovered."
						confirmLabel="Save"
						confirmVariant="destructive"
						onConfirm={() => void save()}
						onClose={() => {
							setConfirming(false);
						}}
					>
						<ul className="m-0 flex list-disc flex-col gap-1 pl-5 text-[13.5px]">
							{deletions.map((line) => (
								<li key={line}>{line}</li>
							))}
						</ul>
					</ConfirmDialog>
				</div>
			</div>
		</div>
	);
}
