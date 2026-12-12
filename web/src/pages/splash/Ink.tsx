import { SLA_RING, STEP_RING, UNDERLINE } from "./ink-data";

type Segment = readonly number[];

function Strokes({ segments, animated }: { segments: readonly Segment[]; animated: boolean }) {
	return (
		<g style={{ color: "var(--brand)" }}>
			{segments.map(([x1 = 0, y1 = 0, x2 = 0, y2 = 0, width = 1, seconds = 0, delay = 0]) => (
				<path
					key={`${String(x1)},${String(y1)},${String(x2)},${String(y2)}`}
					className={animated ? "sp-spp" : undefined}
					d={`M${String(x1)},${String(y1)}L${String(x2)},${String(y2)}`}
					strokeWidth={width}
					pathLength={animated ? 1 : undefined}
					fill="none"
					stroke="currentColor"
					strokeLinecap="round"
					strokeLinejoin="round"
					style={animated ? { animation: `sp-draw ${String(seconds)}s linear ${String(delay)}s forwards` } : undefined}
				/>
			))}
		</g>
	);
}

/** A brush underline for a word in a heading; the hero's draws itself in. */
export function InkUnderline({ animated = false, className }: { animated?: boolean; className?: string }) {
	return (
		<svg className={className} viewBox="-2 -10 154 22" aria-hidden="true">
			<Strokes segments={UNDERLINE} animated={animated} />
		</svg>
	);
}

export function InkRing({ className }: { className?: string }) {
	return (
		<svg className={className} viewBox="-20 -20 40 40" aria-hidden="true">
			<Strokes segments={STEP_RING} animated={false} />
		</svg>
	);
}

export function SlaRing({ className }: { className?: string }) {
	return (
		<svg className={className} viewBox="0 0 440 220" aria-hidden="true">
			<Strokes segments={SLA_RING} animated={false} />
		</svg>
	);
}
