import { Eyebrow, MoreLink, Sub, Wrap } from "./primitives";
import { SELF_HOST_URL } from "./links";

const FACTS = [
	{ label: "Kubernetes", value: "1.35 or newer" },
	{ label: "Releases", value: "One bundle, pinned by digest, applied by Flux" },
	{ label: "Isolation", value: "Every app pod in its own user namespace" },
	{ label: "Smallest install", value: "A single cluster" },
] as const;

/** The design draws this section on a fixed dark page, whatever the theme. */
const DARK =
	"[--bg:#141416] [--fg:#f4f4f2] [--fg2:#c9c9c4] [--fg3:#8f8f8a] [--fg4:#6b6b67] [--panel:#1d1d20] [--raise:#1d1d20] [--line:#2a2a2e] [--line2:#36363b] [--brand:#7c9cff] [--ok:oklch(0.75_0.14_150)]";

export function SelfHost() {
	return (
		<section id="self-host" className={`${DARK} mt-[110px] scroll-mt-20 bg-background py-[120px] text-foreground`}>
			<Wrap>
				<Eyebrow>Self-host</Eyebrow>
				<h2 className="mt-2.5 mb-0 max-w-[760px] text-[clamp(34px,4.4vw,56px)] leading-[1.02] font-medium tracking-[-0.045em] text-balance">
					Run all of it yourself.
				</h2>
				<Sub>Control plane, workers, gateway, telemetry and secrets. Open source, on clusters you own.</Sub>
				<dl className="mt-11 mb-0 grid grid-cols-2 border-t border-line min-[981px]:grid-cols-4">
					{FACTS.map((fact) => (
						<div
							key={fact.label}
							className="flex flex-col gap-1 border-b border-line py-3.5 pr-4 [&:not(:first-child)]:border-l [&:not(:first-child)]:pl-[18px]"
						>
							<dt className="text-[12.5px] text-fg3">{fact.label}</dt>
							<dd className="m-0 text-[14.5px] text-foreground">{fact.value}</dd>
						</div>
					))}
				</dl>
				<div className="mt-5">
					<MoreLink href={SELF_HOST_URL}>Self-hosting guide</MoreLink>
				</div>
			</Wrap>
		</section>
	);
}
