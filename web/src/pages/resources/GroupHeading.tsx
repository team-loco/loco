import { ArchiveIcon, CirclePlayIcon, ServerIcon } from "lucide-react";

const GROUPS = {
	service: { name: "Services", icon: ServerIcon },
	job: { name: "Jobs", icon: CirclePlayIcon },
	bucket: { name: "Buckets", icon: ArchiveIcon },
};

/** Heads one type's rows in the dashboard's resources card with its icon, name and number of matching resources. */
export function GroupHeading({ kind, count }: { kind: keyof typeof GROUPS; count: number | undefined }) {
	const { name, icon: Icon } = GROUPS[kind];
	return (
		<h3 className="m-0 flex h-11 items-center gap-2 px-5 pt-2.5 text-[13.5px] font-medium">
			<Icon aria-hidden="true" className="size-3.5 text-fg3" />
			{name} {count !== undefined && <span className="font-mono text-[11.5px] font-normal text-fg3">{count}</span>}
		</h3>
	);
}
