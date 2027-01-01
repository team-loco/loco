import {
	ArchiveIcon,
	ChevronDownIcon,
	CirclePlayIcon,
	DatabaseIcon,
	HardDriveIcon,
	ListOrderedIcon,
	PlusIcon,
	ServerIcon,
	ZapIcon,
} from "lucide-react";
import type { ReactNode } from "react";
import { Link } from "react-router";

import { Button } from "@/components/design/Button";
import {
	DropdownMenu,
	DropdownMenuContent,
	DropdownMenuItem,
	DropdownMenuTrigger,
} from "@/components/design/DropdownMenu";

const SOON: { label: string; icon: ReactNode }[] = [
	{ label: "Database", icon: <DatabaseIcon /> },
	{ label: "Cache", icon: <ZapIcon /> },
	{ label: "Queue", icon: <ListOrderedIcon /> },
];

export function NewResourceMenu({
	serviceHref,
	jobHref,
	bucketHref,
	volumeHref,
	disabled,
	pending = false,
}: {
	serviceHref: string;
	jobHref: string;
	bucketHref: string;
	volumeHref: string;
	disabled: boolean;
	/** The action is inert only until a limit is known, so it keeps its enabled look. */
	pending?: boolean;
}) {
	const links = [
		{ href: serviceHref, label: "New service", icon: <ServerIcon /> },
		{ href: jobHref, label: "New job", icon: <CirclePlayIcon /> },
		{ href: bucketHref, label: "New bucket", icon: <ArchiveIcon /> },
		{ href: volumeHref, label: "New volume", icon: <HardDriveIcon /> },
	];
	return (
		<DropdownMenu>
			<DropdownMenuTrigger
				disabled={disabled}
				render={<Button className={pending ? "disabled:cursor-pointer disabled:opacity-100" : undefined} />}
			>
				<PlusIcon />
				New resource
				<ChevronDownIcon className="opacity-70" />
			</DropdownMenuTrigger>
			<DropdownMenuContent align="end" aria-label="Resource types" className="w-[230px]">
				{links.map((link) => (
					<DropdownMenuItem key={link.label} render={<Link to={link.href} />}>
						<span className="flex text-fg3">{link.icon}</span>
						{link.label}
					</DropdownMenuItem>
				))}
				{SOON.map((type) => (
					<DropdownMenuItem key={type.label} disabled className="data-disabled:opacity-100">
						<span className="flex text-fg3">{type.icon}</span>
						<span className="flex-1 text-fg3">{type.label}</span>
						<span className="text-[11.5px] text-fg3">Soon</span>
					</DropdownMenuItem>
				))}
			</DropdownMenuContent>
		</DropdownMenu>
	);
}
