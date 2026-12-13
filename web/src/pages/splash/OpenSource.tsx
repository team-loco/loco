import { GITHUB_URL, SELF_HOST_URL } from "./links";
import { Eyebrow, MoreLink, SectionTitle, Sub, Wrap } from "./primitives";

const TECH = [
	"Go",
	"Kubernetes",
	"Envoy",
	"Let's Encrypt",
	"OpenTelemetry",
	"ClickHouse",
	"PostgreSQL",
	"OpenBao",
	"BuildKit",
] as const;

/** The design draws this section on a fixed dark page, whatever the theme. */
const DARK = "[--bg:#141416] [--fg:#f4f4f2] [--fg2:#c9c9c4] [--fg3:#8f8f8a] [--line:#2a2a2e] [--brand:#7c9cff]";

export function OpenSource() {
	return (
		<section id="open-source" className={`${DARK} mt-[110px] scroll-mt-20 bg-background py-20 text-foreground`}>
			<Wrap className="grid items-center gap-10 min-[981px]:grid-cols-[minmax(0,1fr)_minmax(0,1.05fr)] min-[981px]:gap-16">
				<div>
					<Eyebrow>Open source</Eyebrow>
					<SectionTitle>100% open source and self-hostable.</SectionTitle>
					<Sub>MIT licensed. Run it on your own clusters.</Sub>
					<div className="mt-5 flex flex-wrap gap-x-7 gap-y-5">
						<MoreLink href={GITHUB_URL}>Source on GitHub</MoreLink>
						<MoreLink href={SELF_HOST_URL}>Self-hosting guide</MoreLink>
					</div>
				</div>
				<div>
					<p className="m-0 text-[14px] text-fg3">Built on reliable, performant tech</p>
					<ul className="m-0 mt-4 grid list-none grid-cols-2 border-t border-line p-0 min-[521px]:grid-cols-3">
						{TECH.map((name) => (
							<li
								key={name}
								className="border-b border-line py-[15px] pr-3 pl-0 text-[19px] font-medium tracking-[-0.01em] text-foreground"
							>
								{name}
							</li>
						))}
					</ul>
				</div>
			</Wrap>
		</section>
	);
}
