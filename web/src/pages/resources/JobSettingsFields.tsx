import { useId } from "react";
import type { RegionInfo } from "@gen/loco/resource/v1/resource_pb";

import { CommandFields } from "@/components/design/CommandFields";
import { Field } from "@/components/design/Field";
import { Input } from "@/components/design/Input";
import { Notice } from "@/components/design/Notice";
import { RegionCard, RegionCards } from "@/components/design/RegionCards";
import { SliderValue, StepSlider, stepLabel } from "@/components/design/StepSlider";
import { isManualJob, MULTI_REGION_NOTE, TIME_ZONES, describeSchedule } from "@/lib/job";
import { runsInSeveralRegions, type JobSettings, type JobSettingsErrors } from "@/lib/job-form";
import { DrawerSection } from "./DrawerSection";
import { cpuWith, memoryWith, type SizeOptions } from "@/lib/sizing";

const NON_DIGITS_RE = /\D/g;

type FieldsProps = {
	value: JobSettings;
	errors: JobSettingsErrors;
	disabled?: boolean;
	onChange: (patch: Partial<JobSettings>) => void;
};

export function RegionFields({
	value,
	errors,
	regions,
	envName,
	disabled = false,
	onChange,
	healthUnknown = false,
}: FieldsProps & { regions: readonly RegionInfo[]; envName: string; healthUnknown?: boolean }) {
	const regionNames = [...new Set([...regions.map((r) => r.region), ...value.regions])].toSorted();
	return (
		<>
			{regionNames.length === 0 ? (
				<span className="text-[13px] text-fg3">No cluster serves {envName} yet.</span>
			) : (
				<RegionCards
					aria-label="Regions"
					value={value.regions}
					disabled={disabled}
					onValueChange={(next: string[]) => {
						if (next.length > 0) onChange({ regions: next });
					}}
				>
					{regionNames.map((name) => {
						const last = value.regions.length === 1 && value.regions.includes(name);
						return (
							<RegionCard
								key={name}
								name={name}
								value={name}
								health={regions.find((r) => r.region === name)}
								healthUnknown={healthUnknown}
								configured={value.regions.includes(name)}
								aria-disabled={last || undefined}
								title={last ? "A job needs at least one region" : undefined}
							/>
						);
					})}
				</RegionCards>
			)}
			{errors.regions !== undefined && <span className="text-[12.5px] text-bad-fg">{errors.regions}</span>}
			{runsInSeveralRegions(value.regions) && (
				<Notice tone="warn" title="This job runs once per region">
					{MULTI_REGION_NOTE}
				</Notice>
			)}
		</>
	);
}

export function SizeFields({
	value,
	sizes,
	disabled = false,
	onChange,
}: Pick<FieldsProps, "value" | "disabled" | "onChange"> & { sizes: SizeOptions }) {
	const cpuOptions = cpuWith(sizes.cpu, value.cpu);
	const memoryOptions = memoryWith(sizes.memory, value.memory);
	return (
		<>
			<Field label="CPU" aside={<SliderValue text={stepLabel(cpuOptions, value.cpu)} />}>
				<StepSlider
					label="CPU"
					options={cpuOptions}
					value={value.cpu}
					disabled={disabled}
					onChange={(cpu) => {
						onChange({ cpu });
					}}
				/>
			</Field>
			<Field label="Memory" aside={<SliderValue text={stepLabel(memoryOptions, value.memory)} />}>
				<StepSlider
					label="Memory"
					options={memoryOptions}
					value={value.memory}
					disabled={disabled}
					onChange={(memory) => {
						onChange({ memory });
					}}
				/>
			</Field>
		</>
	);
}

export function LimitFields({ value, errors, disabled = false, onChange }: FieldsProps) {
	return (
		<div className="grid grid-cols-2 gap-x-[18px] gap-y-3.5 max-sm:grid-cols-1">
			<Field label="Retries" hint="How many times a failed run starts again." error={errors.retries}>
				<Input
					value={value.retries}
					inputMode="numeric"
					className="font-mono"
					disabled={disabled}
					aria-invalid={errors.retries !== undefined}
					onChange={(e) => {
						onChange({ retries: e.target.value.replace(NON_DIGITS_RE, "") });
					}}
				/>
			</Field>
			<Field label="Time limit (seconds)" hint="For a run with its retries." error={errors.timeoutSeconds}>
				<Input
					value={value.timeoutSeconds}
					inputMode="numeric"
					className="font-mono"
					disabled={disabled}
					aria-invalid={errors.timeoutSeconds !== undefined}
					onChange={(e) => {
						onChange({ timeoutSeconds: e.target.value.replace(NON_DIGITS_RE, "") });
					}}
				/>
			</Field>
		</div>
	);
}

/** The schedule, regions, size, command, retries and time limit of a job. */
export function JobSettingsFields({
	value,
	errors,
	regions,
	envName,
	sizes,
	disabled = false,
	onChange,
}: FieldsProps & { regions: readonly RegionInfo[]; envName: string; sizes: SizeOptions }) {
	const zoneListId = useId();
	const words = errors.schedule === undefined ? describeSchedule(value.schedule) : "";
	let hint = words;
	if (isManualJob(value.schedule.trim())) hint = "Leave empty to run only on request.";
	else if (words === value.schedule.trim()) hint = "Five fields: minute, hour, day of month, month, day of week.";
	return (
		<div className="flex flex-col gap-6">
			<DrawerSection title="Schedule">
				<div className="grid grid-cols-[minmax(0,1.4fr)_minmax(0,1fr)] gap-x-[18px] gap-y-3.5 max-sm:grid-cols-1">
					<Field label="Schedule (optional)" hint={hint} error={errors.schedule}>
						<Input
							value={value.schedule}
							className="font-mono"
							placeholder="Manual"
							autoComplete="off"
							spellCheck={false}
							disabled={disabled}
							aria-invalid={errors.schedule !== undefined}
							onChange={(e) => {
								onChange({ schedule: e.target.value });
							}}
						/>
					</Field>
					<Field label="Time zone" hint="An IANA name, such as Europe/Berlin. Empty runs in UTC.">
						<Input
							value={value.timeZone}
							list={zoneListId}
							className="font-mono"
							placeholder="UTC"
							autoComplete="off"
							spellCheck={false}
							disabled={disabled}
							onChange={(e) => {
								onChange({ timeZone: e.target.value });
							}}
						/>
						<datalist id={zoneListId}>
							{TIME_ZONES.map((zone) => (
								<option key={zone} value={zone} />
							))}
						</datalist>
					</Field>
				</div>
			</DrawerSection>
			<DrawerSection title="Regions">
				<RegionFields
					value={value}
					errors={errors}
					regions={regions}
					envName={envName}
					disabled={disabled}
					onChange={onChange}
				/>
			</DrawerSection>
			<DrawerSection title="Size of a run">
				<SizeFields value={value} sizes={sizes} disabled={disabled} onChange={onChange} />
			</DrawerSection>
			<DrawerSection title="Command">
				<CommandFields value={value} disabled={disabled} onChange={onChange} />
			</DrawerSection>
			<DrawerSection title="Retries and time limit">
				<LimitFields value={value} errors={errors} disabled={disabled} onChange={onChange} />
			</DrawerSection>
		</div>
	);
}
