import { useId, useState, type ReactNode } from "react";
import { ArrowRightIcon, CheckIcon, ChevronDownIcon, ChevronUpIcon, CopyIcon, TextWrapIcon, XIcon } from "lucide-react";

import { HistogramSlider } from "@/components/design/Slider";
import { Button } from "@/components/design/Button";
import { cn } from "@/lib/utils";

export function Dot({ className, color, size = 7 }: { className?: string; color?: string; size?: number }) {
	return (
		<span
			className={cn("shrink-0 rounded-[2px]", className)}
			style={{ width: size, height: size, ...(color !== undefined ? { background: color } : {}) }}
		/>
	);
}

export interface VolumeSegment {
	value: number;
	color: string;
}

export interface VolumeBucket {
	label: string;
	segments: VolumeSegment[];
}

export const VOLUME_BARS_HEIGHT = "h-[72px]";

export function VolumeBars({
	buckets,
	label,
	onPick,
}: {
	buckets: VolumeBucket[];
	label: string;
	onPick: (index: number) => void;
}) {
	const [active, setActive] = useState<number | null>(null);
	const labelId = useId();
	const max = Math.max(1, ...buckets.map((b) => b.segments.reduce((a, s) => a + s.value, 0)));
	const last = buckets.length - 1;
	const current = active === null ? null : Math.min(active, last);
	const move = (to: number) => {
		setActive(Math.max(0, Math.min(last, to)));
	};

	const bucketAt = (e: React.MouseEvent<HTMLElement>) => {
		const rect = e.currentTarget.getBoundingClientRect();
		return Math.floor(((e.clientX - rect.left) / rect.width) * buckets.length);
	};
	return (
		<div
			data-slot="volume-bars"
			title={current === null ? undefined : buckets[current]?.label}
			className={cn("relative cursor-pointer rounded-sm", VOLUME_BARS_HEIGHT)}
		>
			<div className="pointer-events-none absolute inset-0 flex items-end gap-0.5">
				{buckets.map((b, i) => (
					<div
						key={String(i)}
						className={cn(
							"flex h-full min-w-0.5 flex-1 flex-col-reverse overflow-hidden rounded-t-[2px]",
							current === i && "bg-panel2 brightness-90",
						)}
					>
						{b.segments.map((s, j) => (
							<span
								key={String(j)}
								className="block w-full shrink-0 not-first:shadow-[inset_0_-1px_0_var(--panel)]"
								style={{ height: `${String((s.value / max) * 100)}%`, background: s.color }}
							/>
						))}
					</div>
				))}
			</div>
			<span id={labelId} className="sr-only">
				{label}
			</span>
			<span aria-live="polite" className="sr-only">
				{current === null ? "" : buckets[current]?.label}
			</span>
			<HistogramSlider
				aria-labelledby={labelId}
				value={[current ?? Math.max(0, last)]}
				min={0}
				max={Math.max(0, last)}
				disabled={buckets.length === 0}
				onBlur={() => {
					setActive(null);
				}}
				onMouseMove={(e) => {
					move(bucketAt(e));
				}}
				onMouseLeave={() => {
					setActive(null);
				}}
				onClick={(e) => {
					onPick(Math.max(0, Math.min(last, bucketAt(e))));
				}}
				onKeyDownCapture={(e) => {
					// From rest the thumb sits on the last bar; the first arrow starts at either end.
					if (current === null && (e.key === "ArrowRight" || e.key === "ArrowLeft")) {
						e.preventDefault();
						move(e.key === "ArrowRight" ? 0 : last);
					}
				}}
				onKeyDown={(e) => {
					if (e.key === "Enter" && current !== null) {
						e.preventDefault();
						onPick(current);
					}
				}}
				onValueChange={(value) => {
					move([value].flat()[0] ?? last);
				}}
				className="absolute inset-0"
			/>
		</div>
	);
}

export function CopyButton({
	copied,
	onCopy,
	title = "Copy",
	className,
}: {
	copied: boolean;
	onCopy: () => void;
	title?: string;
	className?: string;
}) {
	return (
		<Button
			variant="ghost"
			size="icon-xs"
			title={title}
			onClick={(e) => {
				e.stopPropagation();
				onCopy();
			}}
			className={cn("size-5.5 text-fg4 hover:text-foreground", copied && "text-ok-fg hover:text-ok-fg", className)}
		>
			{copied ? <CheckIcon className="size-3" /> : <CopyIcon className="size-3" />}
		</Button>
	);
}

/** A plain monospace block with a copy button in its corner and, when `onWrap` is set, a wrap button beside it. */
export function PlainCode({
	children,
	copied,
	copyLabel,
	onCopy,
	wrap = true,
	onWrap,
	fill = false,
	className,
}: {
	children: ReactNode;
	copied: boolean;
	copyLabel: string;
	onCopy: () => void;
	wrap?: boolean;
	onWrap?: ((wrap: boolean) => void) | undefined;
	fill?: boolean;
	className?: string | undefined;
}) {
	return (
		<div
			data-slot="code-block"
			className={cn(
				"relative rounded-lg bg-panel shadow-[inset_0_0_0_1px_var(--line)]",
				fill && "flex min-h-0 flex-1 flex-col",
			)}
		>
			{onWrap !== undefined && (
				<Button
					variant="outline"
					size="icon-xs"
					aria-label="Wrap lines"
					title="Wrap lines"
					aria-pressed={wrap}
					onClick={() => {
						onWrap(!wrap);
					}}
					className={cn("absolute top-1.5 right-[38px] bg-panel dark:bg-panel", wrap ? "text-foreground" : "text-fg3")}
				>
					<TextWrapIcon className="size-3.5" />
				</Button>
			)}
			<Button
				variant="outline"
				size="icon-xs"
				aria-label={copied ? "Copied" : copyLabel}
				title={copyLabel}
				onClick={onCopy}
				className={cn("absolute top-1.5 right-1.5 bg-panel dark:bg-panel", copied ? "text-ok-fg" : "text-fg3")}
			>
				{copied ? <CheckIcon className="size-3.5" /> : <CopyIcon className="size-3.5" />}
			</Button>
			<pre
				className={cn(
					"m-0 overflow-auto py-3 pl-3.5 font-mono text-[11.5px] leading-[1.55] text-foreground",
					fill ? "min-h-0 flex-1" : "max-h-[320px]",
					onWrap === undefined ? "pr-11" : "pr-[76px]",
					wrap ? "break-words whitespace-pre-wrap" : "whitespace-pre",
					className,
				)}
			>
				{children}
			</pre>
		</div>
	);
}

export function JumpButton({
	icon,
	label,
	hint,
	onClick,
}: {
	icon: ReactNode;
	label: ReactNode;
	hint?: ReactNode;
	onClick?: (() => void) | undefined;
}) {
	const disabled = onClick === undefined;
	return (
		<button
			type="button"
			disabled={disabled}
			onClick={onClick}
			className={cn(
				"flex h-8.5 w-full items-center gap-2 rounded-sm border border-line bg-background px-2.5 text-left text-foreground",
				disabled ? "cursor-not-allowed text-fg4" : "cursor-pointer hover:border-fg4 hover:bg-panel",
			)}
		>
			<span className={cn("flex [&_svg]:size-[15px]", disabled ? "text-fg4" : "text-fg3")}>{icon}</span>
			<span className="min-w-0 flex-1 truncate">{label}</span>
			{hint !== undefined && <span className="text-sm whitespace-nowrap text-fg3">{hint}</span>}
			<ArrowRightIcon className="size-3.5 text-fg4" />
		</button>
	);
}

export function PanelNav({
	onPrev,
	onNext,
	onClose,
}: {
	onPrev: (() => void) | null;
	onNext: (() => void) | null;
	onClose: () => void;
}) {
	return (
		<>
			<Button
				variant="ghost"
				size="icon"
				title="Newer"
				aria-label="Newer"
				disabled={onPrev === null}
				onClick={onPrev ?? undefined}
				className="text-fg3 hover:text-foreground disabled:opacity-35"
			>
				<ChevronUpIcon className="size-[15px]" />
			</Button>
			<Button
				variant="ghost"
				size="icon"
				title="Older"
				aria-label="Older"
				disabled={onNext === null}
				onClick={onNext ?? undefined}
				className="text-fg3 hover:text-foreground disabled:opacity-35"
			>
				<ChevronDownIcon className="size-[15px]" />
			</Button>
			<Button
				variant="ghost"
				size="icon"
				title="Close"
				aria-label="Close"
				onClick={onClose}
				className="text-fg3 hover:text-foreground"
			>
				<XIcon className="size-3.5" />
			</Button>
		</>
	);
}

export const PAGE_SIZES = [25, 50, 100];
