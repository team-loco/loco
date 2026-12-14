import { useRef, useState } from "react";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import type { RegionInfo } from "@gen/loco/resource/v1/resource_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";

import { Button } from "@/components/design/Button";
import { Dialog, DialogBody, DialogClose, DialogContent, DialogFooter } from "@/components/design/Dialog";
import { EmptyState } from "@/components/design/EmptyState";
import { Field } from "@/components/design/Field";
import { InlineCode, withCode } from "@/components/design/InlineCode";
import { Input } from "@/components/design/Input";
import { Notice } from "@/components/design/Notice";
import { RegionCard, RegionCards } from "@/components/design/RegionCards";
import { SheetBody, SheetFooter } from "@/components/design/Sheet";
import { Spinner } from "@/components/design/Spinner";
import { useBucketCreate } from "@/hooks/useBucketCreate";
import { useDrafts } from "@/hooks/useDrafts";
import { useMyScopes } from "@/hooks/useMyScopes";
import { useTakenKeys } from "@/hooks/useTakenKeys";
import { BUCKET_KEYS, parseMaxSize } from "@/lib/bucket";
import { rulesValid, ruleProblems, type RuleDraft } from "@/lib/bucket-expiry";
import { bucketRegion, type BucketDraft, type BucketEdits } from "@/lib/drafts";
import { toast } from "@/lib/toast";
import { derivedSlugError, nameError, slug as slugOf } from "@/lib/slug";
import { ExpiryRules } from "@/pages/bucket/ExpiryRules";
import { DrawerSection, FooterError } from "./DrawerSection";
import { TypeChip } from "./TypeChip";

const MAX_NAME_LENGTH = 63;
const NO_RULES: readonly RuleDraft[] = [];

function blockedNotice(canWrite: boolean, hasEnvironment: boolean): { title: string; body: string } | null {
	if (!canWrite)
		return {
			title: "You can't create resources here",
			body: "Creating a resource needs write access to this workspace.",
		};
	if (!hasEnvironment) return { title: "No environments yet", body: "Create an environment before adding a resource." };
	return null;
}

export function NewBucket({
	orgId,
	workspaceId,
	env,
	loading,
	onClose,
	onCreated,
}: {
	orgId: string;
	workspaceId: string;
	env: Environment | undefined;
	loading: boolean;
	onClose: () => void;
	onCreated: (draftId: string) => void;
}) {
	const store = useDrafts(orgId, workspaceId, env?.id);
	const scopes = useMyScopes();
	const [name, setName] = useState("");
	const taken = useTakenKeys(workspaceId, [name], store.drafts);
	const continuedRef = useRef(false);
	const waiting = scopes.isLoading || loading;
	const problem = nameError(name, taken.names) ?? derivedSlugError(name, taken.slugs);
	const shownProblem = name === "" ? null : problem;
	const ready = !waiting && problem === null;
	const canWrite = scopes.holds(orgId, workspaceId, Scope.WRITE);
	const notice = waiting ? null : blockedNotice(canWrite, env !== undefined);
	return (
		<Dialog
			open
			onOpenChange={(open) => {
				if (!open) onClose();
			}}
		>
			<DialogContent
				title={
					<span className="flex items-center gap-2.5">
						<TypeChip type="bucket" />
						New bucket
					</span>
				}
				titleClassName="text-[20px] font-normal tracking-[-0.02em]"
				size="form"
				top
				finalFocus={() => !continuedRef.current}
			>
				{notice !== null ? (
					<>
						<DialogBody>
							<EmptyState title={notice.title}>{notice.body}</EmptyState>
						</DialogBody>
						<DialogFooter>
							<DialogClose render={<Button type="button" variant="outline" />}>Close</DialogClose>
						</DialogFooter>
					</>
				) : (
					<form
						noValidate
						className="contents"
						onSubmit={(e) => {
							e.preventDefault();
							if (!ready) return;
							const id = crypto.randomUUID();
							const draft: BucketDraft = {
								type: "bucket",
								id,
								name: name.trim(),
								slug: slugOf(name),
								createdMs: Date.now(),
								edits: {},
							};
							if (store.create(draft)) {
								continuedRef.current = true;
								onCreated(id);
							} else toast.error("Couldn't save the draft in this browser");
						}}
					>
						<DialogBody>
							<Field label="Name" error={shownProblem}>
								<Input
									autoFocus
									value={name}
									className="h-9"
									placeholder="uploads"
									maxLength={MAX_NAME_LENGTH}
									autoComplete="off"
									aria-invalid={shownProblem !== null}
									onChange={(e) => {
										setName(e.target.value);
									}}
								/>
							</Field>
						</DialogBody>
						<DialogFooter>
							<DialogClose render={<Button type="button" variant="outline" />}>Cancel</DialogClose>
							<Button type="submit" disabled={!ready}>
								Continue
							</Button>
						</DialogFooter>
					</form>
				)}
			</DialogContent>
		</Dialog>
	);
}

const SIZE_PROBLEM = "Use a whole number with Mi, Gi or Ti, such as 500Mi, 10Gi or 2Ti.";

function blocker(region: string, rules: readonly RuleDraft[], maxSize: string): string | null {
	if (region === "") return "Pick a region.";
	if (maxSize !== "" && parseMaxSize(maxSize) === null) return SIZE_PROBLEM;
	const problems = ruleProblems(rules);
	if (problems.some((p) => p.days)) return "Enter a number of days for each rule.";
	if (problems.some((p) => p.duplicate)) return "Two rules cover the same folder.";
	if (!rulesValid(rules)) return "Use folder names separated by /.";
	return null;
}

/** The sections and footer of a bucket draft; the draft panel supplies the header. */
export function BucketForm({
	workspaceId,
	env,
	draft,
	regions,
	defaultRegion,
	holder,
	onEdit,
	onCreated,
	onDiscard,
}: {
	workspaceId: string;
	env: Environment;
	draft: BucketDraft;
	regions: RegionInfo[];
	defaultRegion: string;
	holder: string | null;
	onEdit: (edits: BucketEdits) => void;
	onCreated: (resourceId: string) => void;
	onDiscard: () => void;
}) {
	const { isPending, error, create, clearError } = useBucketCreate(workspaceId, env);
	const [tried, setTried] = useState(false);
	const region = bucketRegion(draft, regions, defaultRegion);
	const rules = draft.edits.rules ?? NO_RULES;
	const regionNames = [...new Set([...regions.map((info) => info.region), ...(region === "" ? [] : [region])])];
	const maxSize = draft.edits.maxSize ?? "";
	const limit = parseMaxSize(maxSize);
	const problem = blocker(region, rules, maxSize);
	const edit = (edits: BucketEdits) => {
		clearError();
		onEdit(edits);
	};
	return (
		<form
			noValidate
			className="contents"
			onSubmit={(e) => {
				e.preventDefault();
				setTried(true);
				if (problem !== null || isPending) return;
				void create({
					name: draft.name,
					description: draft.edits.description ?? "",
					region,
					rules,
					...(limit === null ? {} : { maxSizeBytes: limit }),
				}).then((id) => {
					if (id !== undefined) onCreated(id);
				});
			}}
		>
			<SheetBody className="gap-0 py-0 [&>*]:border-b [&>*]:border-line [&>*]:py-5 [&>*:last-child]:border-b-0">
				{holder !== null && (
					<div>
						<Notice>
							{`${holder} already uses this name or slug in this workspace. Creating this draft will fail; discard it and start again with another name.`}
						</Notice>
					</div>
				)}
				<DrawerSection title="Region">
					{regionNames.length === 0 ? (
						<span className="text-[13px] text-fg3">{withCode`No cluster serves ${env.name} yet.`}</span>
					) : (
						<RegionCards
							single
							aria-label="Region"
							value={region === "" ? [] : [region]}
							onValueChange={(next: string[]) => {
								const [chosen] = next;
								if (chosen !== undefined) edit({ region: chosen });
							}}
						>
							{regionNames.map((regionName) => (
								<RegionCard
									key={regionName}
									name={regionName}
									value={regionName}
									aria-label={`Store in ${regionName}`}
									health={regions.find((info) => info.region === regionName)}
									configured={regionName === region}
								/>
							))}
						</RegionCards>
					)}
					<span className="text-[12.5px] text-fg3">Objects are stored here. A bucket lives in one region.</span>
				</DrawerSection>
				<DrawerSection title="Size limit">
					<span className="-mt-1 text-[12.5px] text-fg3">
						Optional. The most the bucket may store; a write past it is refused. Without one, the platform's limit
						applies.
					</span>
					<Input
						aria-label="Size limit"
						className="max-w-48 font-mono"
						placeholder="Platform limit"
						autoComplete="off"
						aria-invalid={maxSize !== "" && parseMaxSize(maxSize) === null}
						value={maxSize}
						onChange={(e) => {
							edit({ maxSize: e.target.value.replace(/\s/g, "") });
						}}
					/>
					<span className="text-[12.5px] text-fg3">Such as 500Mi, 10Gi or 2Ti.</span>
				</DrawerSection>
				<DrawerSection title="Expire objects">
					<span className="-mt-1 text-[12.5px] text-fg3">
						Optional. Each rule deletes objects in a folder a set number of days after they were written.
					</span>
					<ExpiryRules
						rules={rules}
						onChange={(next) => {
							edit({ rules: next });
						}}
					/>
				</DrawerSection>
				<DrawerSection title="Variables it provides">
					<span className="-mt-1 text-[12.5px] text-fg3">
						{withCode`Other resources in ${env.slug} read the bucket with these. Keys are made when the bucket is.`}
					</span>
					<ul className="m-0 flex list-none flex-col divide-y divide-line rounded-control border border-line p-0">
						{BUCKET_KEYS.map((key) => (
							<li key={key} className="flex items-center justify-between gap-3 px-3 py-2 font-mono text-[12.5px]">
								<span className="truncate">{key}</span>
								<span className="truncate text-fg3">{`\${{ ${draft.slug}.${key} }}`}</span>
							</li>
						))}
					</ul>
				</DrawerSection>
			</SheetBody>
			<SheetFooter className="flex-wrap items-center">
				<span className="flex min-w-0 flex-1 flex-col gap-0.5 text-[12.5px] text-fg3 max-sm:basis-full">
					<span>
						To <InlineCode>{env.slug}</InlineCode>
					</span>
					<FooterError message={(tried ? problem : null) ?? error} />
				</span>
				<Button type="button" variant="destructive-outline" disabled={isPending} onClick={onDiscard}>
					Discard draft
				</Button>
				<Button type="submit" className="max-w-full" disabled={isPending}>
					{isPending && <Spinner aria-hidden />}
					<span className="truncate">{`Create ${draft.name}`}</span>
				</Button>
			</SheetFooter>
		</form>
	);
}
