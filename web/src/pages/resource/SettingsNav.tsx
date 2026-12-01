import { useEffect, useState } from "react";

import { cn } from "@/lib/utils";

const SPY_VIEWPORT_FRACTION = 0.3;

/** The last section whose top is within the upper part of the viewport. */
function sectionInView(ids: readonly string[]): string | undefined {
	const present = ids.filter((id) => document.getElementById(id) !== null);
	let found = present[0];
	for (const id of present) {
		const top = document.getElementById(id)?.getBoundingClientRect().top;
		if (top !== undefined && top <= window.innerHeight * SPY_VIEWPORT_FRACTION) found = id;
	}
	return found;
}

/** The list of a settings page's sections; the one in view is highlighted. */
export function SettingsNav({ sections }: { sections: readonly { id: string; label: string }[] }) {
	const [current, setCurrent] = useState(sections[0]?.id);
	useEffect(() => {
		const ids = sections.map((section) => section.id);
		const follow = () => {
			setCurrent(sectionInView(ids));
		};
		document.addEventListener("scroll", follow, { capture: true, passive: true });
		return () => {
			document.removeEventListener("scroll", follow, { capture: true });
		};
	}, [sections]);
	return (
		<nav aria-label="Settings sections" className="flex flex-row flex-wrap gap-0.5 md:sticky md:top-18 md:flex-col">
			{sections.map((section) => (
				<a
					key={section.id}
					href={`#${section.id}`}
					aria-current={current === section.id ? "true" : undefined}
					onClick={() => {
						setCurrent(section.id);
					}}
					className={cn(
						"flex h-8 items-center rounded-md px-2.5 text-[13.5px] text-fg2 hover:bg-panel aria-[current=true]:bg-panel aria-[current=true]:font-medium aria-[current=true]:text-foreground",
					)}
				>
					{section.label}
				</a>
			))}
		</nav>
	);
}
