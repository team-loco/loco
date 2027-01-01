import { useState } from "react";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import type { RegionInfo } from "@gen/loco/resource/v1/resource_pb";

import { withCode } from "@/components/design/InlineCode";
import { Notice } from "@/components/design/Notice";
import { RegionCard, RegionCards } from "@/components/design/RegionCards";
import { SheetBody } from "@/components/design/Sheet";
import { useStorageCreate } from "@/hooks/useStorageCreate";
import { rulesToSpec, rulesValid, ruleProblems, type RuleDraft } from "@/lib/bucket-expiry";
import { storageRegion, type BucketDraft, type BucketEdits } from "@/lib/drafts";
import { ExpiryRules } from "@/pages/bucket/ExpiryRules";
import { DraftFooter } from "./DraftFooter";
import { DrawerSection } from "./DrawerSection";

const NO_RULES: readonly RuleDraft[] = [];

function blocker(region: string, rules: readonly RuleDraft[]): string | null {
	if (region === "") return "Pick a region.";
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
	const { isPending, error, create, clearError } = useStorageCreate(workspaceId, env);
	const [tried, setTried] = useState(false);
	const region = storageRegion(draft, defaultRegion);
	const rules = draft.edits.rules ?? NO_RULES;
	const regionNames = [...new Set([...regions.map((info) => info.region), ...(region === "" ? [] : [region])])];
	const problem = blocker(region, rules);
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
					spec: {
						case: "bucket",
						value: { region, expiryRules: rulesToSpec(rules) },
					},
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
					<span className="text-[12.5px] text-fg3">
						Objects are stored in this region. It can't be changed after the bucket is created.
					</span>
				</DrawerSection>
				<DrawerSection title="Expire objects">
					<span className="-mt-1 text-[12.5px] text-fg3">
						Optional. Each rule deletes objects a set number of days after they were written.
					</span>
					<ExpiryRules
						rules={rules}
						onChange={(next) => {
							edit({ rules: next });
						}}
					/>
				</DrawerSection>
			</SheetBody>
			<DraftFooter
				env={env}
				name={draft.name}
				error={(tried ? problem : null) ?? error}
				pending={isPending}
				onDiscard={onDiscard}
			/>
		</form>
	);
}
