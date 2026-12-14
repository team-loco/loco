import { useMutation } from "@connectrpc/connect-query";
import { useState } from "react";
import { updateResource } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";

import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { DangerZone } from "@/components/design/DangerZone";
import { Field } from "@/components/design/Field";
import { InlineCode } from "@/components/design/InlineCode";
import { Input } from "@/components/design/Input";
import { Notice } from "@/components/design/Notice";
import { SaveBar } from "@/components/design/SaveBar";
import { NEEDS_ADMIN, NEEDS_WRITE } from "@/hooks/useMyScopes";
import { useTakenKeys } from "@/hooks/useTakenKeys";
import { BUCKET_DELETE_TEXT, configuredBucket, formatBinary, maxSizeText, parseMaxSize } from "@/lib/bucket";
import { deletesSooner, rulesFromSpec, rulesToSpec, rulesValid, sameRules, type RuleDraft } from "@/lib/bucket-expiry";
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
import { useBucketStorage } from "./useBucketStorage";

const NAV = [
	{ id: "set-size", label: "Size limit" },
	{ id: "set-expire", label: "Expire objects" },
	{ id: "set-region", label: "Region" },
	{ id: "set-general", label: "General" },
	{ id: "set-danger", label: "Danger zone" },
];

interface BucketForm {
	name: string;
	description: string;
	rules: RuleDraft[];
	maxSize: string;
}

function baseline(resource: Resource, environmentId: string): BucketForm {
	return {
		name: resource.name,
		description: resource.description ?? "",
		rules: rulesFromSpec(configuredBucket(resource, environmentId)?.expiryRules ?? []),
		maxSize: maxSizeText(configuredBucket(resource, environmentId)?.maxSizeBytes),
	};
}

/** Whether the typed limit changes the bucket's own: text that is not the shown one and not the same number of bytes. */
function limitChanged(text: string, shown: string, own: bigint | undefined): boolean {
	if (text.trim() === shown) return false;
	const bytes = parseMaxSize(text);
	return bytes === null || bytes !== own;
}

/** Whether a bucket that stores `stored` bytes holds more than `limit`; false while either is unknown. */
function holdsMoreThan(stored: number | undefined, limit: bigint | null): boolean {
	return stored !== undefined && limit !== null && stored > Number(limit);
}

/** What is wrong with the size limit text, or null; a limit that was set can be changed but not removed. */
function sizeProblem(text: string): string | null {
	const typed = text.trim();
	if (typed === "") return "A limit can't be removed here. Set another size, or remove it with loco.yaml.";
	return parseMaxSize(typed) === null ? "Use a whole number with Mi, Gi or Ti, such as 500Mi, 10Gi or 2Ti." : null;
}

function limitHint(own: string, effective: bigint | undefined, state: { loading: boolean; failed: boolean }): string {
	if (own !== "") return "Such as 500Mi, 10Gi or 2Ti.";
	if (state.loading) return "Checking the platform's limit.";
	if (state.failed) return "Couldn't read the platform's limit.";
	return effective === undefined
		? "Such as 500Mi, 10Gi or 2Ti. The bucket has no limit of its own."
		: `The bucket has no limit of its own; the platform's limit of ${formatBinary(Number(effective))} applies.`;
}

/** The settings of a bucket: its size limit, expiry rules, name and description save to the API; its region never changes. */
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
	const storage = useBucketStorage(resource, environmentId);
	const [confirming, setConfirming] = useState(false);
	const base = baseline(resource, environmentId);
	const region = configuredBucket(resource, environmentId)?.region ?? "";
	const [edits, setEdits] = useState<Partial<BucketForm>>({});
	const [saving, setSaving] = useState(false);
	const [error, setError] = useState<string | null>(null);
	const form: BucketForm = { ...base, ...edits };
	const nameEdited = form.name.trim() !== base.name;
	const descriptionEdited = form.description.trim() !== base.description;
	const rulesEdited = !sameRules(form.rules, base.rules);
	const typedBytes = parseMaxSize(form.maxSize);
	const sizeEdited = limitChanged(form.maxSize, base.maxSize, configuredBucket(resource, environmentId)?.maxSizeBytes);
	const sizeError = sizeEdited ? sizeProblem(form.maxSize) : null;
	const names = [
		...(nameEdited ? ["Name"] : []),
		...(descriptionEdited ? ["Description"] : []),
		...(sizeEdited ? ["Size limit"] : []),
		...(rulesEdited ? ["Expire objects"] : []),
	];
	const nameProblem = nameEdited
		? (nameError(form.name.trim(), taken.names) ?? derivedSlugError(form.name.trim(), taken.slugs))
		: null;
	const rulesProblem = rulesValid(form.rules) ? null : "rules";
	const problems = [nameProblem, sizeError, rulesProblem];
	let blocked: string | null = null;
	if (nameEdited && !taken.ready) blocked = "Resource names must load before saving.";
	else if (problems.some((problem) => problem !== null)) blocked = "Fix the highlighted fields first.";

	// What saving does to the objects stored now: rules that delete sooner, and a limit below what is stored.
	const newLimit = sizeEdited ? typedBytes : null;
	const deletions =
		rulesEdited && rulesProblem === null
			? deletesSooner(configuredBucket(resource, environmentId)?.expiryRules ?? [], form.rules)
			: [];
	const stored = storage.sizeBytes;
	const refusesWrites = holdsMoreThan(stored, newLimit);
	const consequences = refusesWrites
		? [
				...deletions,
				`The bucket holds ${formatBinary(stored ?? 0)}, more than the new limit of ${formatBinary(Number(newLimit))}. Writes are refused until objects are deleted.`,
			]
		: deletions;

	// The one place the update request is built.
	const save = async () => {
		setConfirming(false);
		setSaving(true);
		setError(null);
		try {
			await update.mutateAsync({
				resourceId: resource.id,
				...(nameEdited ? { name: form.name.trim() } : {}),
				...(descriptionEdited ? { description: form.description.trim() } : {}),
				...(rulesEdited || sizeEdited
					? {
							environmentId,
							revision: resourceConfiguration(resource, environmentId)?.revision ?? 0n,
							...(rulesEdited ? { bucketExpiryRules: { rules: rulesToSpec(form.rules) } } : {}),
							...(newLimit === null ? {} : { bucketMaxSizeBytes: newLimit }),
						}
					: {}),
			});
			await onSaved();
			toast.success("Saved");
			setEdits({});
		} catch (err) {
			const message = getErrorMessage(err, "Couldn't save the settings");
			setError(message);
			toast.error(message);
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
						id="set-size"
						title="Size limit"
						hint="The most the bucket may store. A write past it is refused. Without a limit of its own, the platform's limit applies."
					>
						<Field
							label="Limit"
							hint={limitHint(base.maxSize, storage.limitBytes, {
								loading: storage.limitLoading,
								failed: storage.limitFailed,
							})}
							error={sizeError}
						>
							<Input
								value={form.maxSize}
								className="max-w-48 font-mono"
								placeholder="Platform limit"
								autoComplete="off"
								disabled={disabled}
								aria-invalid={sizeError !== null}
								onChange={(e) => {
									patch({ maxSize: e.target.value });
								}}
							/>
						</Field>
					</SettingsBlock>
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
							onSave={() => {
								if (consequences.length > 0) setConfirming(true);
								else void save();
							}}
						/>
					)}
					<ConfirmDialog
						open={confirming}
						title={deletions.length > 0 ? "Delete objects sooner?" : "Save a limit below what is stored?"}
						description={
							deletions.length > 0
								? "These changes delete objects that exist now. Deleted objects cannot be recovered."
								: "The bucket refuses writes until it holds less than the limit."
						}
						confirmLabel="Save"
						confirmVariant={deletions.length > 0 ? "destructive" : "default"}
						onConfirm={() => void save()}
						onClose={() => {
							setConfirming(false);
						}}
					>
						<ul className="m-0 flex list-disc flex-col gap-1 pl-5 text-[13.5px]">
							{consequences.map((line) => (
								<li key={line}>{line}</li>
							))}
						</ul>
					</ConfirmDialog>
				</div>
			</div>
		</div>
	);
}
