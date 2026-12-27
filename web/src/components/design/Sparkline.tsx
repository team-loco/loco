import { cn } from "@/lib/utils";

const W = 200;
const H = 40;

/**
 * A filled line of `values`, scaled to its own peak, drawn in the current text colour. An undefined value
 * holds its place along the line, which passes over it.
 */
export function Sparkline({
	values,
	fill = 0.08,
	className,
}: {
	values: readonly (number | undefined)[];
	fill?: number;
	className?: string;
}) {
	const known = values.flatMap((v, i) => (v === undefined ? [] : [[i, v] as const]));
	if (known.length < 2) return <div aria-hidden="true" className={className} />;
	const peak = Math.max(...known.map(([, v]) => v));
	const points = known.map(([i, v]) => [(i / (values.length - 1)) * W, H - 2 - (peak === 0 ? 0 : v / peak) * (H - 6)]);
	const line = points.map(([x = 0, y = 0], i) => `${i === 0 ? "M" : "L"}${x.toFixed(1)} ${y.toFixed(1)}`).join(" ");
	return (
		<svg
			viewBox={`0 0 ${W.toString()} ${H.toString()}`}
			preserveAspectRatio="none"
			aria-hidden="true"
			className={cn("block w-full overflow-visible", className)}
		>
			<path
				d={`${line} L${points.at(-1)![0]!.toFixed(1)} ${H.toString()} L${points[0]![0]!.toFixed(1)} ${H.toString()} Z`}
				fill="currentColor"
				opacity={fill}
			/>
			<path d={line} fill="none" stroke="currentColor" strokeWidth={1.4} vectorEffect="non-scaling-stroke" />
		</svg>
	);
}
