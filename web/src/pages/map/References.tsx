import type { VariableReference } from "@gen/loco/resource/v1/resource_pb";

import { InlineCode } from "@/components/design/InlineCode";
import { RegionChips } from "@/components/design/PlacementChips";

/** One row per variable, with the output it reads when that has another name. */
export function ReferenceList({ references }: { references: readonly VariableReference[] }) {
	return (
		<ul className="m-0 flex list-none flex-col gap-1 p-0 text-[12px] text-fg3">
			{references.map((reference) => (
				<li key={`${reference.variable} ${reference.key}`}>
					<InlineCode>{reference.variable}</InlineCode>
					{reference.key !== reference.variable && (
						<>
							{" reads "}
							<InlineCode>{reference.key}</InlineCode>
						</>
					)}
				</li>
			))}
		</ul>
	);
}

export function Unresolved({ target, regions }: { target: string; regions: readonly string[] }) {
	return (
		<div className="flex flex-col gap-1 text-[12px] text-bad-fg">
			<span>
				<InlineCode>{target}</InlineCode> has no private address in
			</span>
			<RegionChips regions={regions} />
		</div>
	);
}
