import { useState } from "react";

import { Field } from "@/components/design/Field";
import { Input } from "@/components/design/Input";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { TIME_ZONES, describeSchedule } from "@/lib/cron";
import {
	buildSchedule,
	parseSchedule,
	SCHEDULE_PRESETS,
	type ScheduleParts,
	type SchedulePreset,
} from "@/lib/cron-schedule";
import type { CronSettings, CronSettingsErrors } from "@/lib/cron-form";
import { formatDateTime } from "@/lib/time";
import { useTimePreferences } from "@/lib/use-time-preferences";
import { cn } from "@/lib/utils";

import { relativeLabel } from "./runs";

const DAYS = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];
const NON_DIGITS_RE = /\D/g;
const SELECT =
	"h-8.5 w-full rounded-control border border-line2 bg-raise px-2.5 text-[13.5px] text-foreground focus-visible:border-fg3 focus-visible:ring-3 focus-visible:ring-foreground/8 focus-visible:outline-none disabled:opacity-45";

/** The schedule of a cron job as a preset with its values, or an expression, and a preview of what it means. */
export function CronScheduleEditor({
	value,
	errors,
	disabled,
	saved,
	nextMs,
	nowMs,
	onChange,
}: {
	value: Pick<CronSettings, "schedule" | "timeZone">;
	errors: CronSettingsErrors;
	disabled: boolean;
	/** The schedule and time zone the job runs now, which the upcoming times belong to. */
	saved: Pick<CronSettings, "schedule" | "timeZone">;
	nextMs: readonly number[];
	nowMs: number;
	onChange: (patch: Partial<CronSettings>) => void;
}) {
	const pref = useTimePreferences();
	const [parts, setParts] = useState<ScheduleParts>(() => parseSchedule(value.schedule));
	const zone = value.timeZone === "" ? "UTC" : value.timeZone;
	const zones = TIME_ZONES.includes(zone) ? TIME_ZONES : [zone, ...TIME_ZONES];
	const update = (patch: Partial<ScheduleParts>) => {
		const next = { ...parts, ...patch };
		setParts(next);
		const schedule = buildSchedule(next);
		if (schedule !== undefined) onChange({ schedule });
	};
	const pick = (preset: SchedulePreset) => {
		const fresh = preset === "custom" ? parts : { ...parseSchedule(""), ...parts, preset };
		update({ ...fresh, preset });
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
					if (next !== undefined) pick(next.value);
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
				<Field label="Time zone">
					<select
						aria-label="Time zone"
						value={zone}
						disabled={disabled}
						className={cn(SELECT, "font-mono text-[12.5px]")}
						onChange={(e) => {
							onChange({ timeZone: e.target.value });
						}}
					>
						{zones.map((name) => (
							<option key={name} value={name}>
								{name}
							</option>
						))}
					</select>
				</Field>
			</div>
			<div className="flex flex-col gap-1.5 rounded-lg bg-panel2 px-4 py-3.5 text-[13px]">
				<span className="text-[14px]">
					{words === "" ? "Not a valid schedule" : words} <span className="text-fg3">({zone})</span>
				</span>
				<span className="font-mono text-[12px] text-fg3">{value.schedule.trim()}</span>
				{unchanged ? (
					nextMs.slice(0, 3).map((ms) => (
						<span key={ms} className="font-mono text-[12px]">
							Next: {formatDateTime(ms, false, false, pref)}, {relativeLabel(ms, nowMs)}
						</span>
					))
				) : (
					<span className="text-[12.5px] text-fg3">Next times appear after saving.</span>
				)}
			</div>
		</div>
	);
}
