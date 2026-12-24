import { PlusIcon, XIcon } from "lucide-react";

import { Button } from "@/components/design/Button";
import { Input } from "@/components/design/Input";
import { InputGroup, InputGroupAddon, InputGroupInput, InputGroupText } from "@/components/design/InputGroup";
import { pluralize } from "@/lib/format";
import { newRule, normalizePrefix, ruleProblems, type RuleDraft } from "@/lib/bucket-expiry";

function ruleName(prefix: string): string {
	return normalizePrefix(prefix) === "" ? "every object" : normalizePrefix(prefix);
}

function hint(rule: RuleDraft): string {
	const days = /^\d+$/.test(rule.days) && Number(rule.days) > 0 ? pluralize(Number(rule.days), "day") : "? days";
	const prefix = normalizePrefix(rule.prefix);
	return prefix === ""
		? `No folder set. Deletes every object in the bucket ${days} after it was written.`
		: `Deletes objects under ${prefix} ${days} after they were written.`;
}

/** The expiry rule list shared by the create drawer and the bucket settings. */
export function ExpiryRules({
	rules,
	onChange,
	disabled = false,
	empty,
}: {
	rules: readonly RuleDraft[];
	onChange: (rules: RuleDraft[]) => void;
	disabled?: boolean;
	empty?: string;
}) {
	const problems = ruleProblems(rules);
	const edit = (index: number, change: Partial<RuleDraft>) => {
		onChange(rules.map((rule, i) => (i === index ? { ...rule, ...change } : rule)));
	};
	return (
		<div className="flex flex-col gap-2.5">
			{rules.length === 0 && empty !== undefined && <p className="m-0 text-[12.5px] text-fg3">{empty}</p>}
			{rules.length > 0 && (
				<ul className="m-0 flex list-none flex-col divide-y divide-line rounded-control border border-line p-0">
					<li aria-hidden className="flex gap-2 px-2.5 py-1.5 text-[12.5px] text-fg2">
						<span className="flex-1">Folder</span>
						<span className="w-32 shrink-0">Delete after</span>
						<span className="w-7 shrink-0" />
					</li>
					{rules.map((rule, index) => {
						const problem = problems[index];
						return (
							<li key={index} className="flex flex-col gap-1.5 p-2.5">
								<div className="flex items-center gap-2">
									<Input
										aria-label="Folder"
										aria-invalid={problem?.folder === true || problem?.duplicate === true || undefined}
										className="font-mono"
										placeholder="exports/2026/"
										value={rule.prefix}
										disabled={disabled}
										onChange={(e) => {
											edit(index, { prefix: e.target.value.replace(/^\/+/, "") });
										}}
									/>
									<InputGroup className="w-32 shrink-0">
										<InputGroupInput
											aria-label="Days"
											aria-invalid={problem?.days === true || undefined}
											className="font-mono"
											inputMode="numeric"
											maxLength={4}
											value={rule.days}
											disabled={disabled}
											onChange={(e) => {
												edit(index, { days: e.target.value.replace(/\D/g, "") });
											}}
										/>
										<InputGroupAddon align="inline-end">
											<InputGroupText>days</InputGroupText>
										</InputGroupAddon>
									</InputGroup>
									<Button
										variant="ghost"
										size="icon-sm"
										aria-label={`Remove rule for ${ruleName(rule.prefix)}`}
										disabled={disabled}
										onClick={() => {
											onChange(rules.filter((_, i) => i !== index));
										}}
									>
										<XIcon />
									</Button>
								</div>
								{problem?.duplicate === true && (
									<p className="m-0 text-[12.5px] text-bad-fg">Another rule covers this folder.</p>
								)}
								{problem?.folder === true && (
									<p className="m-0 text-[12.5px] text-bad-fg">Use folder names separated by /.</p>
								)}
								{problem?.days === true && (
									<p className="m-0 text-[12.5px] text-bad-fg">Enter a number of days from 1 to 9999.</p>
								)}
								<p className="m-0 text-[12.5px] text-fg3">{hint(rule)}</p>
							</li>
						);
					})}
				</ul>
			)}
			<div>
				<Button
					variant="ghost"
					size="sm"
					disabled={disabled}
					onClick={() => {
						onChange([...rules, newRule()]);
					}}
				>
					<PlusIcon />
					Add rule
				</Button>
			</div>
		</div>
	);
}
