import { LocoLogo } from "@/components/design/LocoLogo";

import { GitHubIcon } from "./GitHubIcon";
import { DOCS_URL, GITHUB_URL } from "./links";

const NAV_LINKS = [
	{ label: "Regions", href: "#regions" },
	{ label: "Architecture", href: "#architecture" },
	{ label: "Telemetry", href: "#telemetry" },
	{ label: "Compare", href: "#compare" },
	{ label: "Self-host", href: "#self-host" },
] as const;

const LINK_CLASS = "rounded-full px-2.5 py-1.5 transition-colors hover:bg-panel hover:text-foreground";

export function SplashNav({ onSignIn, redirecting }: { onSignIn: () => void; redirecting: boolean }) {
	return (
		<header className="pointer-events-none sticky top-3 z-30 flex justify-center px-4">
			<div className="pointer-events-auto flex h-[54px] w-full max-w-[980px] items-center gap-2 rounded-full border border-line bg-background/80 pr-2 pl-4 shadow-[0_10px_30px_-18px_color-mix(in_oklch,var(--fg)_28%,transparent)] backdrop-blur-[14px] backdrop-saturate-150 min-[481px]:gap-[22px] min-[481px]:pl-5">
				<a href="/" className="flex items-center" aria-label="Loco home">
					<LocoLogo className="h-[22px]" />
				</a>
				<nav aria-label="Sections" className="hidden gap-1 text-[14px] text-fg2 min-[981px]:flex">
					{NAV_LINKS.map((link) => (
						<a key={link.label} href={link.href} className={LINK_CLASS}>
							{link.label}
						</a>
					))}
					<a href={DOCS_URL} target="_blank" rel="noopener" className={LINK_CLASS}>
						Docs
					</a>
				</nav>
				<div className="flex-1" />
				<a
					href={GITHUB_URL}
					target="_blank"
					rel="noopener"
					aria-label="Loco source code"
					className="flex p-1.5 text-fg2 transition-colors hover:text-foreground"
				>
					<GitHubIcon className="size-[18px]" />
				</a>
				<button
					type="button"
					onClick={onSignIn}
					disabled={redirecting}
					className="shrink-0 px-2 py-1.5 text-[14px] whitespace-nowrap text-fg2 transition-colors hover:text-foreground disabled:opacity-60"
				>
					Sign in
				</button>
				<button
					type="button"
					onClick={onSignIn}
					disabled={redirecting}
					className="h-[38px] shrink-0 rounded-full bg-primary px-4 text-[14px] font-medium whitespace-nowrap text-primary-foreground disabled:opacity-60"
				>
					Get started
				</button>
			</div>
		</header>
	);
}
