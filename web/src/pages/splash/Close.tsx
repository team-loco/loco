import { InkUnderline } from "./Ink";
import { GITHUB_URL, SELF_HOST_URL } from "./links";
import { DARK_SCOPE, MoreLink, Wrap } from "./primitives";
import { SplashCtas } from "./SplashCtas";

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

const MORE_LINK = "text-fg3 hover:text-foreground";

export function Close({ onSignIn, redirecting }: { onSignIn: () => void; redirecting: boolean }) {
	return (
		<section
			id="open-source"
			aria-labelledby="close-title"
			className={`${DARK_SCOPE} scroll-mt-20 bg-background bg-[radial-gradient(ellipse_60%_50%_at_50%_0%,#1f1f24,transparent_70%)] pt-[52px] pb-7 text-center text-foreground max-[640px]:pt-14`}
		>
			<Wrap>
				<h2
					id="close-title"
					className="mx-auto mt-0 mb-0 text-[clamp(44px,7vw,84px)] leading-[1.02] font-medium tracking-[-0.045em]"
				>
					Own your{" "}
					<span className="relative inline-block">
						cloud
						<InkUnderline className="absolute -bottom-[0.2em] -left-[2%] h-[0.32em] w-[104%] overflow-visible" />
					</span>{" "}
					today.
				</h2>
				<p className="mx-auto mt-[30px] mb-0 text-[20px] leading-[1.4] max-[640px]:text-[17px]">
					100% open source and self-hostable. MIT licensed.
				</p>
				<div className="mx-auto mt-[22px] flex max-w-[1040px] flex-wrap items-center justify-center gap-2">
					<span className="mr-1 text-[14px] text-fg3">Built on</span>
					<ul className="contents list-none">
						{TECH.map((name) => (
							<li
								key={name}
								className="inline-flex h-[30px] items-center rounded-full border border-line2 px-3 text-[13.5px] text-fg2"
							>
								{name}
							</li>
						))}
					</ul>
				</div>
				<div className="mt-10">
					<SplashCtas closing onSignIn={onSignIn} redirecting={redirecting} />
				</div>
				<div className="mt-[22px] flex flex-wrap justify-center gap-x-7">
					<MoreLink href={GITHUB_URL} className={MORE_LINK}>
						Source on GitHub
					</MoreLink>
					<MoreLink href={SELF_HOST_URL} className={MORE_LINK}>
						Self-hosting guide
					</MoreLink>
				</div>
			</Wrap>
		</section>
	);
}
