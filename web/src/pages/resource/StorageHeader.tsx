import { ArrowLeftIcon, EllipsisIcon, Settings2Icon } from "lucide-react";
import type { ReactNode } from "react";
import type { Resource } from "@gen/loco/resource/v1/resource_pb";

import { Button } from "@/components/design/Button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuTrigger } from "@/components/design/DropdownMenu";
import { ToggleChip } from "@/components/design/ToggleChip";
import { useWidth } from "@/hooks/useWidth";
import { Switcher } from "@/pages/resource/ResourceHeader";

/**
 * The head of a bucket's or volume's page: its name, type, status and actions. While the settings are
 * open, a bar under it leads back to the overview.
 */
export function StorageHeader({
	resource,
	environmentId,
	envName,
	type,
	status,
	address,
	actions,
	menu,
	settingsOpen,
	onSettingsOpenChange,
}: {
	resource: Resource;
	environmentId: string;
	envName: string | undefined;
	type: { label: string; icon: ReactNode };
	status: ReactNode;
	address?: ReactNode;
	/** Buttons ahead of the settings toggle. */
	actions?: ReactNode;
	/** The items of the "More actions" menu. */
	menu: ReactNode;
	settingsOpen: boolean;
	onSettingsOpenChange: (open: boolean) => void;
}) {
	const [titleWidth, measureTitle] = useWidth();
	return (
		<>
			<div className="flex flex-wrap items-start justify-between gap-4">
				<div className="flex min-w-0 grow basis-64 flex-col gap-2">
					<div className="flex flex-wrap items-center gap-3">
						<div className="flex items-center gap-1">
							<h1
								ref={measureTitle}
								className="m-0 text-[28px] leading-[1.15] font-normal tracking-[-0.03em] break-all"
							>
								{resource.name}
							</h1>
							<Switcher current={resource} environmentId={environmentId} offset={titleWidth + 4} />
						</div>
						<span
							data-slot="storage-type"
							className="inline-flex h-6 items-center gap-[5px] rounded-[5px] px-2 text-[12.5px] text-fg2 shadow-[inset_0_0_0_1px_var(--line2)] [&_svg]:size-3.5 [&_svg]:text-fg3"
						>
							{type.icon}
							{type.label}
						</span>
						{status}
					</div>
					{address}
					{(resource.description ?? "") !== "" && <p className="m-0 text-[13.5px] text-fg2">{resource.description}</p>}
				</div>
				<div className="flex max-w-full shrink-0 flex-wrap items-center gap-2">
					{actions}
					<ToggleChip
						variant="button"
						className="h-7.5 px-2.5 text-[12.5px]"
						pressed={settingsOpen}
						onPressedChange={onSettingsOpenChange}
					>
						<Settings2Icon />
						Resource settings
					</ToggleChip>
					<DropdownMenu>
						<DropdownMenuTrigger render={<Button variant="outline" size="icon" aria-label="More actions" />}>
							<EllipsisIcon />
						</DropdownMenuTrigger>
						<DropdownMenuContent align="end" className="w-auto min-w-[200px] rounded-lg p-1">
							{menu}
						</DropdownMenuContent>
					</DropdownMenu>
				</div>
			</div>
			{settingsOpen && (
				<div className="flex items-center gap-3 border-b border-line pb-3.5">
					<Button
						variant="outline"
						size="sm"
						onClick={() => {
							onSettingsOpenChange(false);
						}}
					>
						<ArrowLeftIcon />
						Overview
					</Button>
					<span className="text-[13px] text-fg3">
						Settings for {resource.name}
						{envName === undefined ? "" : ` in ${envName}`}
					</span>
				</div>
			)}
		</>
	);
}
