import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { RegionAvailability, type RegionInfo } from "@gen/loco/resource/v1/resource_pb";

import { withCode } from "@/components/design/InlineCode";
import { RegionCard, RegionCards } from "@/components/design/RegionCards";
import { rulesToSpec, rulesValid, ruleProblems, type RuleDraft } from "@/lib/bucket-expiry";
import { storageRegion, type BucketDraft, type BucketEdits } from "@/lib/drafts";
import { ExpiryRules } from "@/pages/bucket/ExpiryRules";
import { DraftForm } from "./DraftForm";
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
	const wanted = storageRegion(draft, defaultRegion);
	// The API creates a bucket only in a listed region with a cluster online.
	const online = regions.some((info) => info.region === wanted && info.availability !== RegionAvailability.OFFLINE);
	const region = online ? wanted : "";
	const rules = draft.edits.rules ?? NO_RULES;
	const problem = blocker(region, rules);
	return (
		<DraftForm
			workspaceId={workspaceId}
			env={env}
			name={draft.name}
			holder={holder}
			problem={problem}
			input={() => ({
				name: draft.name,
				description: draft.edits.description ?? "",
				spec: { case: "bucket", value: { region, expiryRules: rulesToSpec(rules) } },
			})}
			onCreated={onCreated}
			onDiscard={onDiscard}
		>
			{({ clearError }) => {
				const edit = (edits: BucketEdits) => {
					clearError();
					onEdit(edits);
				};
				return (
					<>
						<DrawerSection title="Region">
							{regions.length === 0 ? (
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
									{regions.map((info) => (
										<RegionCard
											key={info.region}
											name={info.region}
											value={info.region}
											aria-label={`Store in ${info.region}`}
											health={info}
											configured={info.region === region}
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
					</>
				);
			}}
		</DraftForm>
	);
}
