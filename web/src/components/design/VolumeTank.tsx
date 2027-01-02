import { cn } from "@/lib/utils";

/** The share of a volume's space from which it counts as nearly full. */
export const VOLUME_NEARLY_FULL = 0.85;

const LEVEL_EMPTY = 28;
const LEVEL_RANGE = 21;

/** A volume drawn as a tank filled to the share of its space in use. Without `used` it is an outline. */
export function VolumeTank({
	used,
	deleting = false,
	strokeWidth = 1.5,
	className,
}: {
	used?: number | undefined;
	deleting?: boolean;
	strokeWidth?: number;
	className?: string;
}) {
	const share = Math.max(0, Math.min(1, used ?? 0));
	const level = LEVEL_EMPTY - share * LEVEL_RANGE;
	const fill = share >= VOLUME_NEARLY_FULL ? "text-warn" : "text-brand";
	return (
		<svg
			viewBox="0 0 28 34"
			fill="none"
			stroke="currentColor"
			strokeWidth={strokeWidth}
			strokeLinecap="round"
			strokeLinejoin="round"
			strokeDasharray={deleting ? "2.2 2.4" : undefined}
			aria-hidden="true"
			className={cn("h-auto shrink-0", className)}
		>
			{share > 0 && (
				<g className={deleting ? "text-fg3" : fill} strokeDasharray="none">
					<path
						d={`M3.2 ${level.toString()} A10.8 3.8 0 0 0 24.8 ${level.toString()} L24.8 28 A10.8 3.8 0 0 1 3.2 28 Z`}
						fill="currentColor"
						fillOpacity={0.28}
						stroke="none"
					/>
					<ellipse cx="14" cy={level} rx="10.8" ry="3.8" fill="currentColor" fillOpacity={0.16} stroke="currentColor" />
				</g>
			)}
			<ellipse cx="14" cy="6.2" rx="10.8" ry="3.8" />
			<path d="M3.2 6.4 C3 13 3.3 21 3.2 28 A10.8 3.8 0 0 0 24.8 28 C24.7 21 25 13 24.8 6.4" />
		</svg>
	);
}
