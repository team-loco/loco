import { CellText } from "@/components/design/DataTable";
import { cn } from "@/lib/utils";

/** Values side by side on one line, each its own text: `long` is cut short when space runs out, and the short `facts` after it stay whole. */
export function Values({ long, facts, className }: { long?: string; facts: string[]; className: string }) {
	return (
		<span className={cn("flex min-w-0 gap-x-3", className)}>
			{long !== undefined && <CellText text={long} />}
			{facts.map((fact) => (
				<span key={fact} className="shrink-0 whitespace-nowrap">
					{fact}
				</span>
			))}
		</span>
	);
}
