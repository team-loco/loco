import type { Fact } from "@/lib/facts";
import { cn } from "@/lib/utils";

/** Labelled facts, one small chip per value. */
export function FactChips({ facts, className }: { facts: readonly Fact[]; className?: string }) {
	if (facts.length === 0) return null;
	return (
		<span className={cn("flex flex-wrap items-center gap-1", className)}>
			{facts.map((fact) => (
				<span
					key={fact.label}
					className="inline-flex items-center gap-1 rounded-[4px] bg-background px-[7px] py-0.5 text-[11.5px] text-fg3 shadow-[inset_0_0_0_1px_var(--line)]"
				>
					{fact.label}
					<span className="font-mono text-fg2">{fact.value}</span>
				</span>
			))}
		</span>
	);
}
