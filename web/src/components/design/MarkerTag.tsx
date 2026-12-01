import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";
import { LABEL_PAD_PX } from "@/lib/deploy-markers";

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
