import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";
import { HIT_PX, LABEL_PAD_PX } from "@/lib/deploy-markers";

/** A chart marker's label box inside an SVG, with its tip on hover. */
export function MarkerTag({
	start,
	y,
	width,
	height,
	label,
	tip,
}: {
	start: number;
	y: number;
	width: number;
	height: number;
	label: string;
	tip: string;
}) {
	return (
		<Tooltip>
			<TooltipTrigger render={<g pointerEvents="all" data-slot="chart-marker" />}>
				<rect x={start} y={y} width={width} height={height} rx={3} fill="var(--panel)" />
				<text x={start + LABEL_PAD_PX} y={y + 10} fill="var(--fg3)">
					{label}
				</text>
			</TooltipTrigger>
			<TooltipContent className="font-mono text-[11.5px] whitespace-pre-line">{tip}</TooltipContent>
		</Tooltip>
	);
}

/** A hover target on a chart marker's line, with its tip, for a marker whose label is left out. */
export function MarkerHit({ x, y, height, tip }: { x: number; y: number; height: number; tip: string }) {
	return (
		<Tooltip>
			<TooltipTrigger
				render={
					<rect
						x={x - HIT_PX / 2}
						y={y}
						width={HIT_PX}
						height={height}
						fill="transparent"
						pointerEvents="all"
						data-slot="chart-marker-hit"
					/>
				}
			/>
			<TooltipContent className="font-mono text-[11.5px] whitespace-pre-line">{tip}</TooltipContent>
		</Tooltip>
	);
}
