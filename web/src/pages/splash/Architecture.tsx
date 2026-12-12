import { ArrowRight, ChevronDown, ChevronUp } from "lucide-react";
import { parseAsInteger, parseAsStringLiteral, useQueryState } from "nuqs";
import { useState } from "react";

import { cn } from "@/lib/utils";

import { ArchDiagram } from "./ArchDiagram";
import { SlaRing } from "./Ink";
import { STATUS_URL } from "./links";
import { Eyebrow, MORE_LINK_CLASS, Section, SectionTitle, Sub } from "./primitives";
import "./splash.css";

const FLOWS = ["request", "deploy", "telemetry", "down"] as const;
const STEPS = [
	{
		title: "A request never leaves its region.",
		body: "DNS points at the region's gateway. TLS ends there and the gateway routes straight to your pods. The control plane is not on the path.",
	},
	{
		title: "One command, every region.",
		body: "The CLI calls the API. The API hands each cluster's agent its placement over a stream that stays open, and the controller rolls it out next to the running version.",
	},
	{
		title: "Telemetry finds its own way home.",
		body: "Collectors in every cluster send logs, metrics and traces to the control plane with a short-lived signed token.",
	},
	{
		title: "The control plane can go down. Your apps don't.",
		body: "Deploys wait until it is back. Traffic keeps flowing, and collectors hold telemetry until ingest answers again.",
	},
] as const;

function tabState(auto: boolean, index: number, step: number): string {
	if (auto) {
		if (index < step) return "done";
		return index === step ? "run" : "";
	}
	return index === step ? "sel" : "";
}

function ArchPanel() {
	const [stepParam, setStepParam] = useQueryState("step", parseAsInteger.withOptions({ history: "replace" }));
	const [autoStep, setAutoStep] = useState(0);
	const auto = stepParam === null;
	const step = auto ? autoStep : Math.max(0, Math.min(STEPS.length - 1, stepParam - 1));
	return (
		<div className="mt-14" id="arch-panel">
			<div
				role="tablist"
				aria-label="How Loco is built"
				className="grid grid-cols-2 gap-[18px] min-[981px]:grid-cols-4"
			>
				{STEPS.map((s, i) => (
					<button
						key={s.title}
						type="button"
						role="tab"
						aria-selected={i === step}
						onClick={() => {
							void setStepParam(i + 1);
						}}
						className={cn(
							"sp-am-tab flex flex-col items-start gap-1.5 p-0 text-left text-fg3 transition-colors duration-200 hover:text-foreground aria-selected:text-foreground focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand",
							tabState(auto, i, step),
						)}
					>
						<span className="sp-am-bar mb-2 block h-0.5 w-full overflow-hidden bg-line">
							<i
								className="block h-full w-0 bg-brand"
								onAnimationEnd={() => {
									if (auto && step === i) setAutoStep((i + 1) % STEPS.length);
								}}
							/>
						</span>
						<span className="font-mono text-[12.5px] text-brand">{`0${String(i + 1)}`}</span>
						<span className="text-[16px] leading-[1.25] font-medium tracking-[-0.01em]">{s.title}</span>
					</button>
				))}
			</div>
			<p className="mt-[22px] mb-0 min-h-[3.2em] max-w-[680px] text-[15.5px] text-fg2">{STEPS[step]?.body}</p>
			<div className={cn("mt-[18px]", `flow-${FLOWS[step] ?? "request"}`)}>
				<ArchDiagram />
			</div>
		</div>
	);
}

export function Architecture() {
	const [open, setOpen] = useQueryState("arch", parseAsStringLiteral(["1"]).withOptions({ history: "replace" }));
	const [, setStep] = useQueryState("step", parseAsInteger.withOptions({ history: "replace" }));
	const Chevron = open === null ? ChevronDown : ChevronUp;
	return (
		<Section id="architecture">
			<div className="grid items-center gap-14 min-[981px]:grid-cols-[minmax(0,1.05fr)_minmax(0,1fr)]">
				<div className="relative flex justify-center py-10">
					<span className="text-[clamp(84px,12vw,168px)] leading-none font-medium tracking-[-0.06em]">
						99.99
						<small className="ml-[0.04em] text-[0.5em] tracking-[-0.02em] text-fg3">%</small>
					</span>
					<SlaRing className="pointer-events-none absolute top-1/2 left-1/2 w-[112%] -translate-x-1/2 -translate-y-1/2 overflow-visible opacity-[0.92]" />
				</div>
				<div>
					<Eyebrow>Architecture</Eyebrow>
					<SectionTitle>Built to stay up.</SectionTitle>
					<Sub>
						The control plane has a 99.99% availability SLA, and your traffic doesn&apos;t depend on it. Requests go
						straight to each region&apos;s gateway.
					</Sub>
					<div className="mt-6 flex flex-wrap items-center gap-[22px]">
						<button
							type="button"
							aria-expanded={open !== null}
							aria-controls="arch-panel"
							onClick={() => {
								void setOpen(open === null ? "1" : null);
								if (open !== null) void setStep(null);
							}}
							className="inline-flex h-[38px] items-center gap-2 rounded-[9px] border border-line2 bg-background px-3.5 text-[14px] font-medium text-foreground hover:bg-panel focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-brand"
						>
							{open === null ? "See how it's built" : "Hide the diagram"}
							<Chevron aria-hidden="true" className="size-[15px]" />
						</button>
						<a href={STATUS_URL} target="_blank" rel="noopener" className={MORE_LINK_CLASS}>
							See our uptime
							<ArrowRight aria-hidden="true" className="size-[15px]" />
						</a>
					</div>
				</div>
			</div>
			{open !== null && <ArchPanel />}
		</Section>
	);
}
