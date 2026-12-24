import { useState } from "react";
import { PlusIcon, XIcon } from "lucide-react";
import type { BucketCorsRule } from "@gen/loco/deployment/v1/bucket_pb";

import { Button } from "@/components/design/Button";
import { CollapsibleRow } from "@/components/design/CollapsibleRow";
import { Field, FieldError } from "@/components/design/Field";
import { Input } from "@/components/design/Input";
import { InputGroup, InputGroupAddon, InputGroupInput, InputGroupText } from "@/components/design/InputGroup";
import { ToggleChip } from "@/components/design/ToggleChip";
import { CORS_METHODS, corsDraft, corsProblems, type CorsDraft } from "@/lib/bucket-cors";

/** The websites that may use a bucket from the browser. A new rule starts from the API's `defaults`, so an origin alone completes it. */
export function CorsRules({
	rules,
	defaults,
	onChange,
	disabled,
}: {
	rules: readonly CorsDraft[];
	defaults: BucketCorsRule | undefined;
	onChange: (rules: CorsDraft[]) => void;
	disabled: boolean;
}) {
	return (
		<div className="flex flex-col gap-2.5">
			{rules.length === 0 && (
				<p className="m-0 text-[12.5px] text-fg3">No origins. Browsers block every website from using this bucket.</p>
			)}
			{rules.length > 0 && (
				<ul className="m-0 flex list-none flex-col divide-y divide-line rounded-control border border-line p-0">
					{rules.map((rule, index) => (
						<CorsRule
							key={index}
							rule={rule}
							defaults={defaults && corsDraft(defaults)}
							disabled={disabled}
							onChange={(change) => {
								onChange(rules.map((current, i) => (i === index ? { ...current, ...change } : current)));
							}}
							onRemove={() => {
								onChange(rules.filter((_, i) => i !== index));
							}}
						/>
					))}
				</ul>
			)}
			<div>
				<Button
					variant="ghost"
					size="sm"
					disabled={disabled || defaults === undefined}
					onClick={() => {
						if (defaults !== undefined) onChange([...rules, corsDraft(defaults)]);
					}}
				>
					<PlusIcon />
					Add origin
				</Button>
			</div>
		</div>
	);
}

function CorsRule({
	rule,
	defaults,
	disabled,
	onChange,
	onRemove,
}: {
	rule: CorsDraft;
	defaults: CorsDraft | undefined;
	disabled: boolean;
	onChange: (change: Partial<CorsDraft>) => void;
	onRemove: () => void;
}) {
	const [open, setOpen] = useState(false);
	const { origins, ...details } = corsProblems(rule);
	const untouched = rule.origins === "";
	return (
		<li className="flex flex-col gap-2.5 p-2.5">
			<div className="flex items-start gap-2">
				<Field
					label="Allowed origins"
					hint="Separate several with commas. * allows every website."
					error={untouched ? undefined : origins}
					className="flex-1"
				>
					<Input
						className="font-mono"
						placeholder="https://app.example.com"
						value={rule.origins}
						disabled={disabled}
						aria-invalid={(!untouched && origins !== undefined) || undefined}
						onChange={(e) => {
							onChange({ origins: e.target.value });
						}}
					/>
				</Field>
				<Button
					variant="ghost"
					size="icon-sm"
					className="mt-6"
					aria-label={`Remove ${untouched ? "empty origin" : rule.origins}`}
					disabled={disabled}
					onClick={onRemove}
				>
					<XIcon />
				</Button>
			</div>
			<CollapsibleRow
				title="Methods and headers"
				summary=""
				open={open || Object.keys(details).length > 0}
				onOpenChange={setOpen}
			>
				<div className="flex flex-col gap-1.5">
					<span className="text-[13px] font-medium">Methods</span>
					<div role="group" aria-label="Methods" className="flex flex-wrap gap-1.5">
						{CORS_METHODS.map((method) => (
							<ToggleChip
								key={method}
								className="font-mono"
								disabled={disabled}
								pressed={rule.methods.includes(method)}
								onPressedChange={(on) => {
									onChange({
										methods: CORS_METHODS.filter((other) => (other === method ? on : rule.methods.includes(other))),
									});
								}}
							>
								{method}
							</ToggleChip>
						))}
					</div>
					{details.methods !== undefined && <FieldError>{details.methods}</FieldError>}
				</div>
				<div className="grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-x-[18px] gap-y-3.5">
					<Field label="Request headers" hint="Headers a page may send." error={details.requestHeaders}>
						<Input
							className="font-mono"
							placeholder={defaults?.requestHeaders}
							value={rule.requestHeaders}
							disabled={disabled}
							aria-invalid={details.requestHeaders !== undefined || undefined}
							onChange={(e) => {
								onChange({ requestHeaders: e.target.value });
							}}
						/>
					</Field>
					<Field
						label="Exposed headers"
						hint="Response headers a page may read. Multipart uploads need ETag."
						error={details.exposedHeaders}
					>
						<Input
							className="font-mono"
							placeholder={defaults?.exposedHeaders}
							value={rule.exposedHeaders}
							disabled={disabled}
							aria-invalid={details.exposedHeaders !== undefined || undefined}
							onChange={(e) => {
								onChange({ exposedHeaders: e.target.value });
							}}
						/>
					</Field>
					<Field label="Max age" hint="How long a browser remembers these rules." error={details.maxAge}>
						<InputGroup>
							<InputGroupInput
								aria-label="Max age"
								className="font-mono"
								inputMode="numeric"
								maxLength={5}
								placeholder={defaults?.maxAge}
								value={rule.maxAge}
								disabled={disabled}
								aria-invalid={details.maxAge !== undefined || undefined}
								onChange={(e) => {
									onChange({ maxAge: e.target.value.replace(/\D/g, "") });
								}}
							/>
							<InputGroupAddon align="inline-end">
								<InputGroupText>seconds</InputGroupText>
							</InputGroupAddon>
						</InputGroup>
					</Field>
				</div>
			</CollapsibleRow>
		</li>
	);
}
