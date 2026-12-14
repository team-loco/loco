import type { ReactNode } from "react";

/** One labelled fact of a detail sheet's definition list. */
export function DetailFact({ term, children }: { term: string; children: ReactNode }) {
	return (
		<div className="grid grid-cols-[110px_minmax(0,1fr)] items-baseline gap-x-4 py-1.5">
			<dt className="text-fg3">{term}</dt>
			<dd className="m-0 min-w-0 [overflow-wrap:anywhere]">{children}</dd>
		</div>
	);
}
