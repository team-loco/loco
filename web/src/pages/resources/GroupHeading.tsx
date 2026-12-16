import { ArchiveIcon, ArrowRightIcon, CirclePlayIcon, ServerIcon } from "lucide-react";
import { Link, useLocation } from "react-router";

import { Button } from "@/components/design/Button";
import { resourcesPath } from "@/lib/routes";

import { typeSearch } from "./table";

const GROUPS = {
	service: { name: "Services", icon: ServerIcon },
	job: { name: "Jobs", icon: CirclePlayIcon },
	bucket: { name: "Buckets", icon: ArchiveIcon },
};

/** Heads one type's rows in the dashboard's resources card with its icon, name and number of matching resources, and links to the resources page filtered to that type. */
export function GroupHeading({
	kind,
	count,
	orgId,
	workspaceId,
}: {
	kind: keyof typeof GROUPS;
	count: number | undefined;
	orgId: string;
	workspaceId: string;
}) {
	const { name, icon: Icon } = GROUPS[kind];
	const { search } = useLocation();
	return (
		<div className="flex h-11 items-center justify-between gap-2 px-5 pt-2.5">
			<h3 className="m-0 flex items-center gap-2 text-[13.5px] font-medium">
				<Icon aria-hidden="true" className="size-3.5 text-fg3" />
				{name} {count !== undefined && <span className="font-mono text-[11.5px] font-normal text-fg3">{count}</span>}
			</h3>
			<Button
				variant="ghost"
				size="sm"
				nativeButton={false}
				aria-label={`View all ${name.toLowerCase()}`}
				render={<Link to={`${resourcesPath(orgId, workspaceId)}${typeSearch(search, kind)}`} />}
			>
				View all
				<ArrowRightIcon />
			</Button>
		</div>
	);
}
