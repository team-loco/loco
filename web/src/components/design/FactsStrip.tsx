import type { ReactNode } from "react";

/** A row of labelled facts about a resource. */
export function FactsStrip({ facts }: { facts: readonly { label: string; value: ReactNode }[] }) {
	return (
		<dl className="m-0 flex flex-wrap gap-x-10 gap-y-3">
			{facts.map(({ label, value }) => (
				<div key={label} className="flex min-w-0 flex-col gap-0.5">
					<dt className="text-[12.5px] text-fg3">{label}</dt>
					<dd className="m-0 text-[14px] break-words">{value}</dd>
				</div>
			))}
		</dl>
	);
}
