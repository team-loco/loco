import { Eyebrow, Section, SectionTitle, Sub } from "./primitives";
import { TraceDemo } from "./TraceDemo";

const POINTS = [
	{
		title: "Logs without setup",
		body: "Everything your service writes to stdout is kept and searchable. JSON lines become fields you can filter on.",
	},
	{
		title: "Metrics and traces from the gateway",
		body: "The gateway records rate, errors and latency per route and opens a span for every request. Add an OpenTelemetry SDK and your spans join it.",
	},
	{
		title: "Logs inside the trace",
		body: "Log lines that carry a trace ID show up under their trace, next to the spans that wrote them.",
	},
] as const;

export function Telemetry() {
	return (
		<Section id="telemetry">
			<Eyebrow>Telemetry</Eyebrow>
			<SectionTitle>OpenTelemetry, built in.</SectionTitle>
			<Sub>Zero setup. Your first request is already traced.</Sub>
			<div className="mt-12 overflow-hidden min-[1100px]:h-[640px] rounded-[14px] border border-line bg-background shadow-[0_30px_60px_-30px_color-mix(in_oklch,var(--fg)_25%,transparent),0_2px_8px_color-mix(in_oklch,var(--fg)_5%,transparent)]">
				<TraceDemo />
			</div>
			<div className="mt-3.5 flex justify-center gap-2 text-center text-[13px] text-fg3">
				The trace viewer from the dashboard, with a sample trace. Click any span, zoom, switch to the waterfall.
			</div>
			<div className="mt-10 grid gap-7 min-[981px]:grid-cols-3">
				{POINTS.map((point) => (
					<div key={point.title}>
						<h3 className="mt-0 mb-1.5 text-[16px] font-medium">{point.title}</h3>
						<p className="m-0 text-[14px] text-fg2">{point.body}</p>
					</div>
				))}
			</div>
		</Section>
	);
}
