import { useSaveAccountPreferences } from "@/lib/preferences";
import { ClockFormat } from "@gen/loco/user/v1/preferences_pb";
import { TimeZoneControl } from "@/components/design/TimeZoneControl";
import { timeZoneLabel } from "@/lib/time";
import { useTimePreferences } from "@/lib/useTimePreferences";
import { useId, useState, type ComponentProps } from "react";
import {
	CheckIcon,
	ChevronDownIcon,
	ChevronLeftIcon,
	ChevronRightIcon,
	ClockIcon,
	CornerDownLeftIcon,
	PauseIcon,
	PlayIcon,
} from "lucide-react";

import { DateTimePicker } from "@/components/design/DateTimePicker";
import { Button } from "@/components/design/Button";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/design/Tabs";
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
	spanLabel,
	toLocalInput,
	type TimeWindow,
	windowLabel,
} from "@/lib/obs-time";

import { useObs } from "./context";

/** The shared time range picker; `live` puts a live toggle in its menu, and picking a range in the menu leaves live. */
export function TimePicker({ live }: { live?: ComponentProps<typeof LiveButton> | undefined }) {
	const { range, setRange, maxMs } = useObs();
	return <TimeRangePicker range={range} setRange={setRange} maxMs={maxMs} live={live} />;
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
	live?: ComponentProps<typeof LiveButton> | undefined;
}) {
	const pref = useTimePreferences();
	const savePreferences = useSaveAccountPreferences();
	const [openedAt] = useState(Date.now);
	const [open, setOpen] = useState(false);
	const [tab, setTab] = useState("relative");
	const [displayOpen, setDisplayOpen] = useState(false);
	const displayId = useId();
	const [text, setText] = useState("");
	const [from, setFrom] = useState({ text: "", ms: Number.NaN });
	const [to, setTo] = useState({ text: "", ms: Number.NaN });
	const [textError, setTextError] = useState<string | null>(null);
	const textErrorId = useId();
	const [customError, setCustomError] = useState<string | null>(null);
	const limit = formatSpan(maxMs);

	const onOpenChange = (next: boolean) => {
		if (next) {
			setTab(range.kind === "absolute" ? "custom" : "relative");
			const bounds = resolveWindow(range, Date.now());
			setFrom({ text: toLocalInput(bounds.from, pref), ms: bounds.from });
			setTo({ text: toLocalInput(bounds.to, pref), ms: bounds.to });
			setText("");
			setTextError(null);
			setCustomError(null);
		}
		setOpen(next);
	};
	const choose = (next: TimeWindow) => {
		if (live?.on) live.onToggle();
		setRange(next);
		setOpen(false);
	};
	const pick = (spanMs: number) => {
		choose({ kind: "relative", spanMs });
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
		choose({ kind: "absolute", from: start, to: end });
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
					{windowLabel(range, pref)}
					<span className="font-mono text-[11px] text-fg3">
						{timeZoneLabel(resolveWindow(range, openedAt).to, pref)}
					</span>
					<ChevronDownIcon className="size-3.5 text-fg3" />
				</PopoverTrigger>
				<PopoverContent align="end" aria-label="Time range" className="w-[340px] max-w-[calc(100vw-24px)] gap-4 p-4">
					<Tabs value={tab} onValueChange={setTab}>
						<div className="flex items-center gap-3">
							<TabsList variant="segmented" aria-label="Range type" className="flex-1">
								<TabsTrigger value="relative" className="flex-1">
									Relative
								</TabsTrigger>
								<TabsTrigger value="custom" className="flex-1">
									Custom
								</TabsTrigger>
							</TabsList>
							{live !== undefined && <LiveButton {...live} />}
						</div>
						<TabsContent value="relative" className="mt-4 flex flex-col gap-3">
							<div className="relative">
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
									placeholder="Enter a duration…"
									className="pr-9 font-mono"
								/>
								<Button
									variant="ghost"
									size="icon-xs"
									className="absolute top-1 right-1"
									aria-label="Apply duration"
									onClick={applyText}
								>
									<CornerDownLeftIcon />
								</Button>
							</div>
							{textError !== null && (
								<span id={textErrorId} role="alert" className="text-[12px] text-bad-fg">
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
								className="grid grid-cols-4 gap-2"
							>
								{(presets ?? presetsWithin(maxMs)).map((ms) => (
									<ToggleGroupItem
										key={ms}
										value={String(ms)}
										aria-label={spanLabel(ms)}
										className="h-8 gap-1 rounded-control border border-line2 text-[13px] font-normal aria-pressed:bg-panel2"
									>
										{formatSpan(ms)}
										{range.kind === "relative" && range.spanMs === ms && <CheckIcon className="size-3" />}
									</ToggleGroupItem>
								))}
							</ToggleGroup>
						</TabsContent>
						<TabsContent value="custom" className="mt-4 flex flex-col gap-4 border-t border-line pt-4">
							<div className="flex flex-col gap-2">
								<span className="text-[12.5px] text-fg3">From</span>
								<DateTimePicker
									label="From"
									value={from.text}
									onChange={(value) => {
										setFrom({ text: value, ms: fromLocalInput(value, pref) });
										setCustomError(null);
									}}
								/>
							</div>
							<div className="flex flex-col gap-2">
								<span className="text-[12.5px] text-fg3">To</span>
								<DateTimePicker
									label="To"
									value={to.text}
									onChange={(value) => {
										setTo({ text: value, ms: fromLocalInput(value, pref) });
										setCustomError(null);
									}}
								/>
							</div>
							{customError !== null && (
								<span role="alert" className="text-[12px] text-bad-fg">
									{customError}
								</span>
							)}
							<Button size="sm" className="self-end" onClick={applyCustom}>
								Apply
							</Button>
						</TabsContent>
					</Tabs>
					<div className="border-t border-line pt-3">
						<button
							type="button"
							aria-expanded={displayOpen}
							aria-controls={displayId}
							onClick={() => {
								setDisplayOpen((value) => !value);
							}}
							className="flex w-full items-center justify-between gap-2 text-[13px]"
						>
							<span className="font-medium">Time display</span>
							<span className="flex items-center gap-2 text-[12px] text-fg3">
								{!displayOpen && (
									<>
										{pref.zone === "utc" ? "UTC" : `Local (${timeZoneLabel(openedAt, pref)})`} · {pref.clock}-hour
									</>
								)}
								<ChevronDownIcon className={displayOpen ? "size-3.5 rotate-180" : "size-3.5"} />
							</span>
						</button>
						{displayOpen && (
							<div id={displayId} className="mt-3 flex flex-col gap-3">
								<div className="flex items-center justify-between gap-2">
									<span className="text-[12.5px] text-fg3">Time zone</span>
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
									<span className="text-[12.5px] text-fg3">Clock</span>
									<ToggleGroup
										variant="segmented"
										aria-label="Clock"
										value={[pref.clock]}
										onValueChange={(values) => {
											const value = values[0];
											if (value !== "24" && value !== "12") return;
											savePreferences({
												clockFormat:
													value === "12" ? ClockFormat.CLOCK_FORMAT_12_HOUR : ClockFormat.CLOCK_FORMAT_24_HOUR,
											});
										}}
									>
										<ToggleGroupItem value="24">24-hour</ToggleGroupItem>
										<ToggleGroupItem value="12">12-hour</ToggleGroupItem>
									</ToggleGroup>
								</div>
							</div>
						)}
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
	className,
}: {
	on: boolean;
	onToggle: () => void;
	disabled?: boolean;
	pending?: boolean;
	title: string;
	className?: string;
}) {
	return (
		<ToggleChip
			variant="button"
			className={className}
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
