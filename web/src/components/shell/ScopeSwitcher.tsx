import { CheckIcon, ChevronsUpDownIcon, PlusIcon, SettingsIcon } from "lucide-react";
import type { ReactNode } from "react";
import { Link } from "react-router";

import { BreadcrumbItem } from "@/components/design/Breadcrumb";
import {
	DropdownMenu,
	DropdownMenuContent,
	DropdownMenuGroup,
	DropdownMenuItem,
	DropdownMenuLabel,
	DropdownMenuSeparator,
	DropdownMenuTrigger,
} from "@/components/design/DropdownMenu";
import { cn } from "@/lib/utils";

const TRIGGER =
	"flex h-6.5 min-w-0 max-w-[220px] items-center gap-[5px] rounded-[5px] px-1.5 -mx-0.5 max-[760px]:gap-0.5 max-[760px]:px-1 font-mono text-[12.5px] whitespace-nowrap text-foreground outline-none transition-colors duration-150 ease-out hover:bg-panel focus-visible:bg-panel aria-expanded:bg-panel";

type SwitcherGear =
	{ label: string; title: string; to: string } | { label: string; title: string; onClick: () => void };

export type SwitcherItem = {
	id: string;
	name: string;
	active: boolean;
	onSelect: () => void;
	/** The gear: a link to a settings page, or a handler that opens a dialog. Absent when the caller cannot edit. */
	gear?: SwitcherGear | undefined;
};

/** The org, workspace and environment crumbs: a trigger, a list with a gear per item, and a create entry. */
export function ScopeSwitcher({
	title,
	label,
	muted = false,
	heading,
	items,
	after,
	create,
}: {
	title: string;
	label: string;
	muted?: boolean;
	heading: string;
	items: SwitcherItem[];
	/** Rows between the list and the create entry. */
	after?: ReactNode;
	/** The create entry; `blocked` is why it is disabled right now. Absent when the caller cannot create. */
	create?: { label: string; blocked?: string | null; onSelect: () => void } | undefined;
}) {
	return (
		<BreadcrumbItem className="min-w-0">
			<DropdownMenu>
				<DropdownMenuTrigger title={title} className={TRIGGER}>
					<span className={cn("truncate", muted && "text-fg3")}>{label}</span>
					<ChevronsUpDownIcon className="size-3.5 shrink-0 text-fg3 max-[760px]:size-3" />
				</DropdownMenuTrigger>
				{/* Fixed, like the sticky top bar: a page scroll leaves the menu by its trigger. */}
				<DropdownMenuContent className="w-[248px]" align="start" sideOffset={6} alignOffset={-4} positionMethod="fixed">
					<DropdownMenuGroup>
						<DropdownMenuLabel className="truncate">{heading}</DropdownMenuLabel>
						{items.map((item) => (
							<DropdownMenuGroup
								key={item.id}
								aria-label={item.name}
								className="group/item relative flex items-center rounded-lg hover:bg-panel focus-within:bg-panel dark:hover:bg-panel2 dark:focus-within:bg-panel2"
							>
								<DropdownMenuItem className="min-w-0 flex-1 pr-9" onClick={item.onSelect}>
									<span className="flex-1 truncate">{item.name}</span>
									{item.active && (
										<CheckIcon className="absolute right-2.5 size-3.5 group-hover/item:opacity-0 group-focus-within/item:opacity-0 pointer-coarse:opacity-0" />
									)}
								</DropdownMenuItem>
								{item.gear !== undefined && (
									<DropdownMenuItem
										render={"to" in item.gear ? <Link to={item.gear.to} /> : undefined}
										onClick={"onClick" in item.gear ? item.gear.onClick : undefined}
										aria-label={item.gear.label}
										title={item.gear.title}
										className="absolute right-0 px-2.5 text-fg3 opacity-0 group-hover/item:opacity-100 group-focus-within/item:opacity-100 pointer-coarse:opacity-100"
									>
										<SettingsIcon className="size-3.5" />
									</DropdownMenuItem>
								)}
							</DropdownMenuGroup>
						))}
					</DropdownMenuGroup>
					{after}
					{create !== undefined && (
						<>
							<DropdownMenuSeparator />
							<DropdownMenuItem
								onClick={create.onSelect}
								disabled={create.blocked != null}
								title={create.blocked ?? undefined}
							>
								<PlusIcon className="text-fg3" />
								{create.label}
							</DropdownMenuItem>
						</>
					)}
				</DropdownMenuContent>
			</DropdownMenu>
		</BreadcrumbItem>
	);
}
