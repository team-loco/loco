import { LayoutGroup, MotionConfig, motion } from "motion/react";
import { useCallback, useId, useState, type ReactNode } from "react";

export const segmentedGroupClass = "rounded-control bg-panel2 p-0.5 data-[variant=line]:rounded-control";
export const segmentedItemClass =
	"relative isolate h-6.5 gap-[7px] rounded-control-inner! border border-transparent px-2.5 text-[12.5px] font-normal text-fg2 after:hidden hover:bg-transparent hover:text-foreground aria-pressed:bg-transparent aria-pressed:text-foreground data-pressed:bg-transparent data-pressed:text-foreground data-active:bg-transparent data-active:text-foreground dark:data-active:border-transparent dark:data-active:bg-transparent dark:data-active:text-foreground";

/** The group jumps to its new place at once and its thumb slides inside it, whatever moves the group on the page. */
export const segmentedRoot = <motion.div layout layoutRoot transition={{ layout: { duration: 0 } }} />;

export function SegmentedScope({ children }: { children: ReactNode }) {
	const id = useId();
	return (
		<MotionConfig reducedMotion="user">
			<LayoutGroup id={id}>{children}</LayoutGroup>
		</MotionConfig>
	);
}

const THUMB_SLIDE = { type: "tween", duration: 0.18, ease: "easeOut" } as const;
const THUMB_SNAP = { duration: 0 } as const;

/** A thumb slides into a newly selected segment. Once it has arrived it snaps, so a segment resizing under it, such as a count loading in, does not slide it. */
export function SegmentedThumb({ value = "selection" }: { value?: string }) {
	const [arriving, setArriving] = useState(true);
	const settleOnMount = useCallback((node: HTMLSpanElement | null) => {
		if (node === null) return;
		const settle = setTimeout(() => {
			setArriving(false);
		}, 0);
		return () => {
			clearTimeout(settle);
		};
	}, []);
	return (
		<motion.span
			ref={settleOnMount}
			aria-hidden
			data-slot="segmented-indicator"
			layoutId={value}
			initial={false}
			transition={arriving ? THUMB_SLIDE : THUMB_SNAP}
			className="pointer-events-none absolute -inset-px -z-10 rounded-control-inner bg-raise shadow-xs ring-1 ring-line dark:shadow-none dark:ring-line2"
		/>
	);
}
