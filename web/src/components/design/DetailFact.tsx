import type { ReactNode } from "react";

/** One labelled fact of a detail sheet's definition list; `labelWidth` sets the label column. */
export function DetailFact({
	term,
	children,
	labelWidth = "110px",
}: {
	term: string;
	children: ReactNode;
	labelWidth?: string;
}) {
	return (
		<div className="grid items-baseline gap-x-4 py-1.5" style={{ gridTemplateColumns: `${labelWidth} minmax(0,1fr)` }}>
			<dt className="text-fg3">{term}</dt>
			<dd className="m-0 min-w-0 [overflow-wrap:anywhere]">{children}</dd>
		</div>
	);
}
