import { useId, useState } from "react";

import { Field } from "@/components/design/Field";
import { Input } from "@/components/design/Input";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { isManualJob, TIME_ZONES, describeSchedule } from "@/lib/job";
import { buildSchedule, parseSchedule, SCHEDULE_PRESETS, type ScheduleParts } from "@/lib/job-schedule";
import type { JobSettings, JobSettingsErrors } from "@/lib/job-form";
import { formatDateTime } from "@/lib/time";
import { useJobTimePreferences } from "./useJobTime";

import { relativeLabel } from "./runs";

const DAYS = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
const NON_DIGITS_RE = /\D/g;

/** The schedule of a job as a preset with its values, or an expression, and a preview of what it means. */
export function JobScheduleEditor({
	value,
	errors,
	disabled,
	saved,
	nextMs,
	nowMs,
	onChange,
}: {
	value: Pick<JobSettings, "schedule" | "timeZone">;
	errors: JobSettingsErrors;
	disabled: boolean;
	/** The schedule and time zone the job runs now, which the upcoming times belong to. */
	saved: Pick<JobSettings, "schedule" | "timeZone">;
	nextMs: readonly number[];
	nowMs: number;
	onChange: (patch: Partial<JobSettings>) => void;
}) {
	const pref = useJobTimePreferences();
	const zoneListId = useId();
	const [parts, setParts] = useState<ScheduleParts>(() => parseSchedule(value.schedule));
	const zone = value.timeZone === "" ? "UTC" : value.timeZone;
	const update = (patch: Partial<ScheduleParts>) => {
		const next = { ...parts, ...patch };
		setParts(next);
		const schedule = buildSchedule(next);
		if (schedule !== undefined) onChange({ schedule });
	};
	const words = errors.schedule === undefined ? describeSchedule(value.schedule) : "";
	const unchanged = value.schedule.trim() === saved.schedule.trim() && zone === (saved.timeZone || "UTC");
	return (
		<div className="flex flex-col gap-4">
			<ToggleGroup
				variant="segmented"
				aria-label="Schedule"
				className="max-w-full self-start overflow-x-auto"
				value={[parts.preset]}
				disabled={disabled}
				onValueChange={(v: string[]) => {
					const next = SCHEDULE_PRESETS.find((p) => p.value === v[0]);
					if (next !== undefined) update({ preset: next.value });
				}}
			>
				{SCHEDULE_PRESETS.map((p) => (
					<ToggleGroupItem key={p.value} value={p.value}>
						{p.label}
					</ToggleGroupItem>
				))}
			</ToggleGroup>
			<div className="grid grid-cols-[repeat(auto-fit,minmax(min(240px,100%),1fr))] gap-x-[18px] gap-y-3.5">
				{parts.preset === "every" && (
					<Field label="Every" error={errors.schedule}>
						<span className="flex items-center gap-2 text-[13px]">
							<Input
								value={parts.every}
								inputMode="numeric"
								className="w-20 font-mono"
								disabled={disabled}
								aria-invalid={errors.schedule !== undefined}
								onChange={(e) => {
									update({ every: e.target.value.replace(NON_DIGITS_RE, "") });
								}}
							/>
							minutes
						</span>
					</Field>
				)}
				{parts.preset === "hourly" && (
					<Field label="At minute" error={errors.schedule}>
						<Input
							value={parts.minute}
							inputMode="numeric"
							className="w-20 font-mono"
							disabled={disabled}
							aria-invalid={errors.schedule !== undefined}
							onChange={(e) => {
								update({ minute: e.target.value.replace(NON_DIGITS_RE, "") });
							}}
						/>
					</Field>
				)}
				{parts.preset === "weekly" && (
					<div className="col-span-full flex flex-col gap-1.5">
						<span className="text-[13px] font-medium">On</span>
						<ToggleGroup
							variant="segmented"
							aria-label="Day"
							className="self-start"
							value={[parts.day]}
							disabled={disabled}
							onValueChange={(v: string[]) => {
								if (v[0] !== undefined) update({ day: v[0] });
							}}
						>
							{DAYS.map((label, index) => (
								<ToggleGroupItem key={label} value={index.toString()}>
									{label}
								</ToggleGroupItem>
							))}
						</ToggleGroup>
					</div>
				)}
				{(parts.preset === "daily" || parts.preset === "weekly") && (
					<Field label="At" error={errors.schedule}>
						<Input
							type="time"
							value={parts.time}
							className="w-36 font-mono"
							disabled={disabled}
							aria-invalid={errors.schedule !== undefined}
							onChange={(e) => {
								if (e.target.value !== "") update({ time: e.target.value });
							}}
						/>
					</Field>
				)}
				{parts.preset === "custom" && (
					<Field
						label="Cron expression"
						hint="Five fields: minute, hour, day of month, month, day of week."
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
				)}
				<Field label="Time zone" hint="An IANA name, such as Europe/Berlin. Empty runs in UTC.">
					<Input
						value={value.timeZone}
						list={zoneListId}
						className="font-mono"
						placeholder="UTC"
						autoComplete="off"
						spellCheck={false}
						disabled={disabled || parts.preset === "manual"}
						onChange={(e) => {
							onChange({ timeZone: e.target.value });
						}}
					/>
					<datalist id={zoneListId}>
						{TIME_ZONES.map((name) => (
							<option key={name} value={name} />
						))}
					</datalist>
				</Field>
			</div>
			<div className="flex flex-col gap-1.5 rounded-lg bg-panel2 px-4 py-3.5 text-[13px]">
				<span className="text-[14px]">
					{words === "" ? "Not a valid schedule" : words}{" "}
					{!isManualJob(value.schedule) && <span className="text-fg3">({zone})</span>}
				</span>
				<span className="font-mono text-[12px] text-fg3">{value.schedule.trim()}</span>
				{!isManualJob(value.schedule) &&
					(unchanged ? (
						nextMs.slice(0, 3).map((ms) => (
							<span key={ms} className="font-mono text-[12px]">
								Next: {formatDateTime(ms, false, false, pref)}, {relativeLabel(ms, nowMs)}
							</span>
						))
					) : (
						<span className="text-[12.5px] text-fg3">Next times appear after saving.</span>
					))}
			</div>
		</div>
	);
}
