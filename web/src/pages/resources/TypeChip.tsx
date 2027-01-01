import { ArchiveIcon, CirclePlayIcon, DatabaseIcon, HardDriveIcon, ServerIcon } from "lucide-react";

const TYPES = {
	database: { label: "Database", icon: <DatabaseIcon className="size-4" /> },
	service: { label: "Service", icon: <ServerIcon className="size-4" /> },
	job: { label: "Job", icon: <CirclePlayIcon className="size-4" /> },
	bucket: { label: "Bucket", icon: <ArchiveIcon className="size-4" /> },
	volume: { label: "Volume", icon: <HardDriveIcon className="size-4" /> },
};

/** The square icon that names a resource type in the new-resource dialog and draft drawer. */
export function TypeChip({ type }: { type: keyof typeof TYPES }) {
	const { label, icon } = TYPES[type];
	return (
		<span
			title={label}
			className="flex size-[30px] shrink-0 items-center justify-center rounded-[8px] bg-panel2 text-fg2"
			aria-hidden
		>
			{icon}
		</span>
	);
}
