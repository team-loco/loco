import { TimeZoneControl } from "@/components/design/TimeZoneControl";
import { timeZoneLabel } from "@/lib/time";
import { useTimePreferences } from "@/lib/use-time-preferences";
import { useId, useState } from "react";
import { ChevronDownIcon, ChevronLeftIcon, ChevronRightIcon, ClockIcon, PauseIcon, PlayIcon } from "lucide-react";

import { DateTimePicker } from "@/components/design/DateTimePicker";
import { Button } from "@/components/design/Button";
import { Input } from "@/components/design/Input";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/design/Popover";
import { ToggleChip } from "@/components/design/ToggleChip";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import {
	checkCustomRange,
	customRangeMessage,
	formatSpan,
	fromLocalInput,
	parseSpan,
	presetsWithin,
	resolveWindow,
	shiftWindow,
	spanExamples,
	spanLabel,
	toLocalInput,
	type TimeWindow,
	windowLabel,
} from "@/lib/obs-time";

import { useObs } from "./context";

export interface LiveControl {
	on: boolean;
	onToggle: () => void;
	onLeave: () => void;
	disabled: boolean;
	pending: boolean;
}

export function TimePicker({ live }: { live?: LiveControl | undefined }) {
	const { range, setRange, maxMs } = useObs();
	return (
		<TimeRangePicker
			range={range}
			setRange={(next) => {
				live?.onLeave();
				setRange(next);
			}}
			maxMs={maxMs}
			live={live}
		/>
	);
}

/** The time range popover: presets, a typed span and a custom range; `presets` overrides the spans within `maxMs`. */
export function TimeRangePicker({
	range,
	setRange,
	maxMs,
	presets,
	live,
}: {
	range: TimeWindow;
	setRange: (window: TimeWindow) => void;
	maxMs: number;
	presets?: readonly number[] | undefined;
	live?: LiveControl | undefined;
}) {
	const pref = useTimePreferences();
	const [openedAt] = useState(Date.now);
	const [open, setOpen] = useState(false);
	const [text, setText] = useState("");
	const [from, setFrom] = useState({ text: "", ms: Number.NaN });
	const [to, setTo] = useState({ text: "", ms: Number.NaN });
	const [textError, setTextError] = useState<string | null>(null);
	const textErrorId = useId();
	const [customError, setCustomError] = useState<string | null>(null);
	const limit = formatSpan(maxMs);

	const onOpenChange = (next: boolean) => {
		if (next) {
			const bounds = resolveWindow(range, Date.now());
			setFrom({ text: toLocalInput(bounds.from, pref), ms: bounds.from });
			setTo({ text: toLocalInput(bounds.to, pref), ms: bounds.to });
			setText("");
			setTextError(null);
			setCustomError(null);
		}
		setOpen(next);
	};
	const pick = (spanMs: number) => {
		setRange({ kind: "relative", spanMs });
		setOpen(false);
	};
	const applyText = () => {
		const span = parseSpan(text);
		if (span === null) {
			setTextError(`Try a span like 15m, 6h or ${limit}.`);
			return;
		}
		if (span > maxMs) {
			setTextError(`Pick a range of ${limit} or less.`);
			return;
		}
		pick(span);
	};
	const applyCustom = () => {
		const start = from.ms;
		const end = to.ms;
		const now = Date.now();
		const problem = checkCustomRange(start, end, now, maxMs);
		if (problem !== null) {
			setCustomError(customRangeMessage(problem, maxMs));
			return;
		}
		setRange({ kind: "absolute", from: start, to: end });
		setOpen(false);
	};

	return (
		<div className="flex h-8 items-stretch overflow-hidden rounded-lg border border-line2 bg-raise">
			<button
				type="button"
				aria-label="Earlier"
				title="Earlier"
				onClick={() => {
					setRange(shiftWindow(range, -1, Date.now()));
				}}
				className="flex items-center px-2 text-fg2 hover:bg-panel hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none focus-visible:ring-inset"
			>
				<ChevronLeftIcon className="size-3.5" />
			</button>
			<Popover open={open} onOpenChange={onOpenChange}>
				<PopoverTrigger
					data-time-range-picker
					className="flex items-center gap-[7px] border-x border-line2 px-2.5 text-[13px] whitespace-nowrap hover:bg-panel focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none focus-visible:ring-inset aria-expanded:bg-panel"
				>
					{live?.on ? (
						<span className="flex items-center gap-1.5 text-ok-fg">
							<span className="size-1.5 rounded-full bg-current" />
							Live
						</span>
					) : (
						<ClockIcon className="size-3.5 text-fg3" />
					)}
					{live?.pending && <span className="text-fg3">Starting…</span>}
					{windowLabel(range, pref)}
					<span className="font-mono text-[11px] text-fg3">
						{timeZoneLabel(resolveWindow(range, openedAt).to, pref)}
					</span>
					<ChevronDownIcon className="size-3.5 text-fg3" />
				</PopoverTrigger>
				<PopoverContent align="end" aria-label="Time range" className="w-[340px] gap-2.5 p-3">
					{live !== undefined && (
						<ToggleChip
							variant="button"
							className="w-full justify-start"
							data-live-button
							pressed={live.on}
							aria-busy={live.pending}
							disabled={live.disabled}
							onPressedChange={() => {
								if (!live.pending) live.onToggle();
							}}
						>
							{live.on ? <PauseIcon /> : <PlayIcon />}
							{live.pending ? "Starting…" : "Live"}
						</ToggleChip>
					)}
					<Input
						autoFocus
						value={text}
						onChange={(e) => {
							setText(e.target.value);
							setTextError(null);
						}}
						onKeyDown={(e) => {
							if (e.key === "Enter") {
								e.preventDefault();
								applyText();
							}
						}}
						aria-label="Type a time range"
						aria-invalid={textError !== null}
						aria-describedby={textError === null ? undefined : textErrorId}
						placeholder={`Date range, like ${spanExamples(maxMs)}`}
						className="font-mono"
					/>
					{textError !== null && (
						<span id={textErrorId} role="alert" className="-mt-1 text-[12px] text-bad-fg">
							{textError}
						</span>
					)}
					<ToggleGroup
						aria-label="Presets"
						value={range.kind === "relative" ? [String(range.spanMs)] : []}
						onValueChange={(values) => {
							const [value] = values;
							if (value !== undefined) pick(Number(value));
							else if (range.kind === "relative") pick(range.spanMs);
						}}
						className="grid grid-cols-2 gap-0.5"
					>
						{(presets ?? presetsWithin(maxMs)).map((ms) => (
							<ToggleGroupItem
								key={ms}
								value={String(ms)}
								className="h-8 justify-start gap-2.5 rounded-sm px-2 text-[13px] font-normal hover:bg-panel aria-pressed:bg-panel2"
							>
								<span className="w-8 font-mono text-[11.5px] text-fg3">{formatSpan(ms)}</span>
								{spanLabel(ms)}
							</ToggleGroupItem>
						))}
					</ToggleGroup>
					<p className="m-0 text-[12px] text-fg3">Ranges up to {limit}.</p>
					<div className="h-px bg-line" />
					<span className="text-[12.5px] text-fg3">Custom range</span>
					<div className="grid grid-cols-[40px_minmax(0,1fr)] items-center gap-2 text-[12px] text-fg3">
						<span>From</span>
						<DateTimePicker
							label="From"
							value={from.text}
							onChange={(value) => {
								setFrom({ text: value, ms: fromLocalInput(value, pref) });
								setCustomError(null);
							}}
						/>
					</div>
					<div className="grid grid-cols-[40px_minmax(0,1fr)] items-center gap-2 text-[12px] text-fg3">
						<span>To</span>
						<DateTimePicker
							label="To"
							value={to.text}
							onChange={(value) => {
								setTo({ text: value, ms: fromLocalInput(value, pref) });
								setCustomError(null);
							}}
						/>
					</div>
					<div className="flex items-center gap-2">
						{customError !== null && (
							<span role="alert" className="text-[12px] text-bad-fg">
								{customError}
							</span>
						)}
						<span className="flex-1" />
						<Button size="sm" onClick={applyCustom}>
							Apply
						</Button>
					</div>
					<div className="flex items-center justify-between gap-2 border-t border-line pt-2.5">
						<span className="text-[12.5px] font-medium">Time zone</span>
						<TimeZoneControl
							short
							onChange={(zone) => {
								const next = { ...pref, zone };
								if (Number.isFinite(from.ms)) setFrom({ ...from, text: toLocalInput(from.ms, next) });
								if (Number.isFinite(to.ms)) setTo({ ...to, text: toLocalInput(to.ms, next) });
							}}
						/>
					</div>
					<div className="flex items-center justify-between gap-2">
						<span className="text-[12.5px] font-medium">Clock</span>
						<ToggleGroup
							variant="segmented"
							aria-label="Clock"
							value={[pref.clock]}
							onValueChange={(values) => {
								const value = values[0];
								if (value === "24" || value === "12") pref.setClock(value);
							}}
						>
							<ToggleGroupItem value="24">24-hour</ToggleGroupItem>
							<ToggleGroupItem value="12">12-hour</ToggleGroupItem>
						</ToggleGroup>
					</div>
				</PopoverContent>
			</Popover>
			<button
				type="button"
				aria-label="Later"
				title="Later"
				disabled={range.kind === "relative"}
				onClick={() => {
					setRange(shiftWindow(range, 1, Date.now()));
				}}
				className="flex items-center px-2 text-fg2 hover:bg-panel hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none focus-visible:ring-inset disabled:opacity-40 disabled:hover:bg-transparent"
			>
				<ChevronRightIcon className="size-3.5" />
			</button>
		</div>
	);
}

export function LiveButton({
	on,
	onToggle,
	disabled = false,
	pending = false,
	title,
}: {
	on: boolean;
	onToggle: () => void;
	disabled?: boolean;
	pending?: boolean;
	title: string;
}) {
	return (
		<ToggleChip
			variant="button"
			data-live-button
			pressed={on}
			aria-busy={pending}
			disabled={disabled}
			title={title}
			onPressedChange={() => {
				// Disabling the button while a tail starts would drop its keyboard focus.
				if (pending) return;
				onToggle();
			}}
		>
			{on ? <PauseIcon /> : <PlayIcon />}
			{pending ? "Starting…" : on ? "Pause" : "Live"}
		</ToggleChip>
	);
}
