import { ArchiveIcon, ArrowRightIcon, CirclePlayIcon, HardDriveIcon, ServerIcon } from "lucide-react";
import { Button } from "@/components/design/Button";
import type { GroupKind } from "./table";
import type { ResourceView } from "./useResourceView";

const GROUPS = {
	service: { name: "Services", icon: ServerIcon },
	job: { name: "Jobs", icon: CirclePlayIcon },
	bucket: { name: "Buckets", icon: ArchiveIcon },
	volume: { name: "Volumes", icon: HardDriveIcon },
};

/** Heads one type's rows with its icon, name and number of matching resources, and narrows the page to that type. */
export function GroupHeading({
	kind,
	count,
	view,
}: {
	kind: GroupKind;
	count: number | undefined;
	view: ResourceView;
}) {
	const { name, icon: Icon } = GROUPS[kind];
	return (
		<div className="flex h-11 items-center justify-between gap-2 px-5 pt-2.5">
			<h3 className="m-0 flex items-center gap-2 text-[13.5px] font-medium">
				<Icon aria-hidden="true" className="size-3.5 text-fg3" />
				{name} {count !== undefined && <span className="font-mono text-[11.5px] font-normal text-fg3">{count}</span>}
			</h3>
			{view.filter.type !== kind && (
				<Button
					variant="ghost"
					size="sm"
					aria-label={`View all ${name.toLowerCase()}`}
					onClick={() => {
						view.setFilter({ type: kind });
					}}
				>
					View all
					<ArrowRightIcon />
				</Button>
			)}
		</div>
	);
}
