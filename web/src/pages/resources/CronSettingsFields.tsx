import { useId } from "react";
import type { RegionInfo } from "@gen/loco/resource/v1/resource_pb";

import { CommandFields } from "@/components/design/CommandFields";
import { Field } from "@/components/design/Field";
import { Input } from "@/components/design/Input";
import { Notice } from "@/components/design/Notice";
import { RegionCard, RegionCards } from "@/components/design/RegionCards";
import { SliderValue, StepSlider, stepLabel } from "@/components/design/StepSlider";
import { MULTI_REGION_NOTE, describeSchedule, timeZoneNames } from "@/lib/cron";
import { runsInSeveralRegions, type CronSettings, type CronSettingsErrors } from "@/lib/cron-form";
import { cpuWith, memoryWith, type SizeOptions } from "@/lib/sizing";

const NON_DIGITS_RE = /\D/g;
const ZONES = timeZoneNames();

function Group({ title, children }: { title: string; children: React.ReactNode }) {
	return (
		<section className="flex flex-col gap-3">
			<h3 className="m-0 text-[14px] font-medium tracking-[-0.01em]">{title}</h3>
			{children}
		</section>
	);
}

/** The schedule, regions, size, command, retries and time limit of a cron job. */
export function CronSettingsFields({
	value,
	errors,
	regions,
	envName,
	sizes,
	disabled = false,
	onChange,
}: {
	value: CronSettings;
	errors: CronSettingsErrors;
	regions: readonly RegionInfo[];
	envName: string;
	sizes: SizeOptions;
	disabled?: boolean;
	onChange: (patch: Partial<CronSettings>) => void;
}) {
	const zoneListId = useId();
	const regionNames = [...new Set([...regions.map((r) => r.region), ...value.regions])].toSorted();
	const cpuOptions = cpuWith(sizes.cpu, value.cpu);
	const memoryOptions = memoryWith(sizes.memory, value.memory);
	const words = errors.schedule === undefined ? describeSchedule(value.schedule) : "";
	return (
		<div className="flex flex-col gap-6">
			<Group title="Schedule">
				<div className="grid grid-cols-[minmax(0,1.4fr)_minmax(0,1fr)] gap-x-[18px] gap-y-3.5 max-sm:grid-cols-1">
					<Field
						label="Schedule"
						hint={
							words === value.schedule.trim() ? "Five fields: minute, hour, day of month, month, day of week." : words
						}
						error={errors.schedule}
					>
						<Input
							value={value.schedule}
							className="font-mono"
							placeholder="0 3 * * *"
							autoComplete="off"
							spellCheck={false}
							disabled={disabled}
							aria-invalid={errors.schedule !== undefined}
							onChange={(e) => {
								onChange({ schedule: e.target.value });
							}}
						/>
					</Field>
					<Field label="Time zone" hint="Empty runs in UTC." error={errors.timeZone}>
						<Input
							value={value.timeZone}
							list={zoneListId}
							className="font-mono"
							placeholder="UTC"
							autoComplete="off"
							spellCheck={false}
							disabled={disabled}
							aria-invalid={errors.timeZone !== undefined}
							onChange={(e) => {
								onChange({ timeZone: e.target.value });
							}}
						/>
						<datalist id={zoneListId}>
							{ZONES.map((zone) => (
								<option key={zone} value={zone} />
							))}
						</datalist>
					</Field>
				</div>
			</Group>

			<Group title="Regions">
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
									configured={value.regions.includes(name)}
									aria-disabled={last || undefined}
									title={last ? "A cron job needs at least one region" : undefined}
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
			</Group>

			<Group title="Size of a run">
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
			</Group>

			<Group title="Command">
				<CommandFields value={value} disabled={disabled} onChange={onChange} />
			</Group>

			<Group title="Retries and time limit">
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
			</Group>
		</div>
	);
}
