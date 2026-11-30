import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";

/** A chart marker's label box inside an SVG, with its tip on hover. */
export function MarkerTag({
	x,
	y,
	width,
	height,
	pad,
	label,
	tip,
}: {
	x: number;
	y: number;
	width: number;
	height: number;
	pad: number;
	label: string;
	tip: string;
}) {
	return (
		<Tooltip>
			<TooltipTrigger render={<g pointerEvents="all" data-slot="chart-marker" />}>
				<rect x={x} y={y} width={width} height={height} rx={3} fill="var(--panel)" />
				<text x={x + pad} y={y + 10} fill="var(--fg3)">
					{label}
				</text>
			</TooltipTrigger>
			<TooltipContent className="font-mono text-[11.5px] whitespace-pre-line">{tip}</TooltipContent>
		</Tooltip>
	);
}
