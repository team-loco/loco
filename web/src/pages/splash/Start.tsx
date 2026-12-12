import { Check, Copy } from "lucide-react";

import { useCopy } from "@/hooks/useCopy";
import { cn } from "@/lib/utils";

import { InkRing } from "./Ink";
import { COPIED_MS, INSTALL_COMMAND } from "./links";
import { Eyebrow, Section, SectionTitle } from "./primitives";

type LineKind = "command" | "plain" | "link";

const STEPS: readonly { title: string; body: string; lines: readonly (readonly [LineKind, string])[] }[] = [
	{
		title: "Install the CLI",
		body: "Verifies the release checksum and installs to ~/.local/bin.",
		lines: [["command", `$ ${INSTALL_COMMAND}`]],
	},
	{
		title: "Sign in",
		body: "Opens your browser. Use --device on a machine without one.",
		lines: [["command", "$ loco login"]],
	},
	{
		title: "Deploy",
		body: "Plan, build, roll out and route.",
		lines: [
			["command", "$ loco deploy"],
			["plain", "Plan for loco.yaml against environment revision 7."],
			["plain", "  ~ web  (needs deploy)"],
			["plain", "Packed 214 files from . (1.8 MiB compressed)"],
			["plain", "Building web from Dockerfile in ."],
			["plain", "Applied. Environment revision is now 8."],
			["plain", "Started deployment for web in us-ca-1."],
			["link", "web: https://web.onloco.app"],
		],
	},
];

const LINE_CLASS: Record<LineKind, string> = { command: "text-foreground", plain: "", link: "text-brand" };

function Step({ index, step }: { index: number; step: (typeof STEPS)[number] }) {
	const [copied, copy] = useCopy(COPIED_MS);
	const command = (step.lines[0]?.[1] ?? "").replace(/^\$ /, "");
	return (
		<div className="flex flex-col gap-2.5">
			<span className="relative flex size-[34px] items-center justify-center font-mono text-[13px]">
				<InkRing className="absolute -inset-1 size-[42px] overflow-visible" />
				{index + 1}
			</span>
			<h3 className="m-0 text-[16px] font-medium">{step.title}</h3>
			<p className="m-0 text-[14px] text-fg2">{step.body}</p>
			<div className="relative rounded-[10px] bg-panel py-3.5 pr-11 pl-4 font-mono text-[12.5px] leading-[1.75] [overflow-wrap:anywhere] text-fg2">
				<button
					type="button"
					aria-label={`Copy ${command}`}
					onClick={() => {
						copy("step", command);
					}}
					className="absolute top-2 right-2 flex size-7 items-center justify-center rounded-md bg-panel text-fg2"
				>
					{copied === null ? (
						<Copy aria-hidden="true" className="size-3.5" />
					) : (
						<Check aria-hidden="true" className="size-3.5" />
					)}
				</button>
				{step.lines.map(([kind, text]) => (
					<div key={text} className={cn(LINE_CLASS[kind])}>
						{text}
					</div>
				))}
			</div>
		</div>
	);
}

export function Start() {
	return (
		<Section>
			<Eyebrow>Start</Eyebrow>
			<SectionTitle>Three commands.</SectionTitle>
			<div className="mt-10 grid gap-[18px] min-[981px]:grid-cols-3">
				{STEPS.map((step, i) => (
					<Step key={step.title} index={i} step={step} />
				))}
			</div>
		</Section>
	);
}
