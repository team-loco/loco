import { accessLabel, accessText, type ScopeName } from "@/lib/access";
import { cn } from "@/lib/utils";

export function LevelChip({
	scopes,
	name,
	nameFirst = false,
	title,
}: {
	scopes: readonly ScopeName[];
	name: string;
	nameFirst?: boolean;
	title?: string;
}) {
	const levelText = <span className={cn("font-medium", accessText(scopes))}>{accessLabel(scopes)}</span>;
	const nameText = <span className="truncate font-mono text-[11.5px]">{name}</span>;
	return (
		<span
			title={title}
			data-slot="chip"
			data-chip
			className="inline-flex h-6 max-w-full items-center gap-1.5 rounded-md bg-foreground/7 px-2 text-[12px] whitespace-nowrap text-fg2"
		>
			{nameFirst ? nameText : levelText}
			{nameFirst ? levelText : nameText}
		</span>
	);
}
