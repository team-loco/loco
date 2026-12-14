import { LocoLogo } from "@/components/design/LocoLogo";

import { DOCS_URL, GITHUB_URL } from "./links";
import { DARK_SCOPE, Wrap } from "./primitives";

const LINK_CLASS = "text-fg3 transition-colors hover:text-foreground";

export function SplashFooter() {
	return (
		<footer className={`${DARK_SCOPE} mt-auto bg-background pb-5 text-foreground`}>
			<Wrap className="flex items-center justify-between gap-6">
				<LocoLogo className="block w-[52px]" />
				<nav aria-label="Footer" className="flex gap-6 text-[13.5px]">
					<a href={DOCS_URL} target="_blank" rel="noopener" className={LINK_CLASS}>
						Docs
					</a>
					<a href={GITHUB_URL} target="_blank" rel="noopener" className={LINK_CLASS}>
						GitHub
					</a>
				</nav>
			</Wrap>
		</footer>
	);
}
