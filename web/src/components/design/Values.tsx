import { CellText } from "@/components/design/DataTable";
import { cn } from "@/lib/utils";

/** Values side by side on one line, each its own text. When space runs out `long` is cut short first, down to 40px, then the `facts`. */
export function Values({ long, facts, className }: { long?: string; facts: string[]; className: string }) {
	return (
		<span className={cn("flex min-w-0 gap-x-3", className)}>
			{long !== undefined && <CellText text={long} className="shrink-9999" />}
			{facts.map((fact) => (
				<CellText key={fact} text={fact} className={cn(long !== undefined && "max-w-[calc(100%-52px)]")} />
			))}
		</span>
	);
}
