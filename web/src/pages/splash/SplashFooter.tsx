import { LocoLogo } from "@/components/design/LocoLogo";

import { Wrap } from "./primitives";
import { DOCS_URL, GITHUB_URL } from "./links";

const LINK_CLASS = "text-fg2 transition-colors hover:text-foreground";

export function SplashFooter() {
	return (
		<footer className="mt-auto border-t border-line bg-background py-[18px]">
			<Wrap className="flex items-center justify-between gap-6">
				<LocoLogo className="block w-16" />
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
