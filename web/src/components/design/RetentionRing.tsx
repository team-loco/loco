import type { ReactNode } from "react";

import { cn } from "@/lib/utils";

const CENTER = 50;

/** A ring that closes as a deleted volume's time to be restored runs out, around `children`. */
export function RetentionRing({
	remaining,
	strokeWidth = 1.5,
	className,
	children,
}: {
	/** The share of the time still left, 0 to 1; undefined draws the track only. */
	remaining: number | undefined;
	/** In hundredths of the ring's width. */
	strokeWidth?: number;
	className?: string;
	children?: ReactNode;
}) {
	const share = Math.max(0, Math.min(1, remaining ?? 0));
	const radius = CENTER - strokeWidth / 2;
	return (
		<span className={cn("relative inline-grid aspect-square shrink-0 place-items-center", className)}>
			<svg viewBox="0 0 100 100" fill="none" aria-hidden="true" className="absolute inset-0 size-full -rotate-90">
				<circle cx={CENTER} cy={CENTER} r={radius} stroke="var(--line2)" strokeWidth={strokeWidth} />
				{share > 0 && (
					<circle
						data-slot="retention-left"
						cx={CENTER}
						cy={CENTER}
						r={radius}
						stroke="var(--warn)"
						strokeWidth={strokeWidth}
						strokeLinecap="round"
						pathLength={1}
						strokeDasharray={`${share.toString()} 1`}
					/>
				)}
			</svg>
			{children}
		</span>
	);
}
