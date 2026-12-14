import {
	ArrowUpRightIcon,
	BellIcon,
	ChevronsUpDownIcon,
	EllipsisIcon,
	FileCodeIcon,
	RadarIcon,
	RotateCwIcon,
	Settings2Icon,
	Trash2Icon,
	Undo2Icon,
} from "lucide-react";
import { useState } from "react";
import { Link, useLocation, useNavigate } from "react-router";
import { switchResourcePath } from "@/lib/routes";
import type { Deployment } from "@gen/loco/deployment/v1/deployment_pb";
import type { EnvironmentStatus, Resource } from "@gen/loco/resource/v1/resource_pb";

import { CopyButton } from "@/components/design/CopyButton";
import { ToggleChip } from "@/components/design/ToggleChip";
import { Button } from "@/components/design/Button";
import {
	DropdownMenu,
	DropdownMenuContent,
	DropdownMenuItem,
	DropdownMenuSeparator,
	DropdownMenuTrigger,
} from "@/components/design/DropdownMenu";
import { Command, CommandEmpty, CommandInput, CommandItem, CommandList } from "@/components/design/Command";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/design/Popover";
import { ResourceStatusBadge, resourceStatusStyle } from "@/components/design/StatusBadge";
import { StatusGlyph } from "@/components/design/StatusGlyph";

import { useOrgWorkspace } from "@/context/ContextProvider";
import { NEEDS_ADMIN, NEEDS_WRITE, useMyScopes } from "@/hooks/useMyScopes";
import { useWidth } from "@/hooks/useWidth";
import { useResourceSearch } from "@/hooks/workspace-resources";
import { environmentStatus } from "@/lib/resource-status";

import { isDeployed, type RegionView } from "./model";

const SWITCHER_PAGE = 25;

function matchesText(resource: Resource, text: string): boolean {
	const q = text.trim().toLowerCase();
	return [resource.name, resource.slug, resource.description ?? ""].some((field) => field.toLowerCase().includes(q));
}

export function Switcher({
	current,
	environmentId,
	offset,
}: {
	current: Resource;
	environmentId: string;
	offset: number;
}) {
	const workspaceId = current.workspaceId;
	const currentId = current.id;
	const [open, setOpen] = useState(false);
	const [text, setText] = useState("");
	const navigate = useNavigate();
	const location = useLocation();
	const { activeOrgId } = useOrgWorkspace();
	const { canListResources } = useMyScopes();
	const {
		resources: found,
		hasMore,
		isSearching,
		error,
	} = useResourceSearch(
		workspaceId,
		text,
		SWITCHER_PAGE,
		open && activeOrgId !== null && canListResources(activeOrgId, workspaceId),
	);
	// The current resource stays in the list while it matches, even when it falls beyond the first page.
	const resources = found.some((r) => r.id === currentId) || !matchesText(current, text) ? found : [current, ...found];
	return (
		<Popover
			open={open}
			onOpenChange={(next) => {
				setOpen(next);
				if (!next) setText("");
			}}
		>
			<PopoverTrigger
				render={<Button variant="ghost" size="icon-sm" aria-label="Switch resource" className="text-fg3" />}
			>
				<ChevronsUpDownIcon />
			</PopoverTrigger>
			<PopoverContent
				align="start"
				alignOffset={-offset}
				className="w-auto max-w-[340px] min-w-[220px] p-0"
				aria-label="Resources"
			>
				<Command shouldFilter={false}>
					{(hasMore || text !== "" || error !== null) && (
						<CommandInput
							compact
							placeholder="Filter resources"
							aria-label="Filter resources"
							value={text}
							onValueChange={setText}
						/>
					)}
					<CommandList className="max-h-80 p-1">
						{error !== null && <div className="px-3 py-3 text-[13px] text-fg3">Couldn’t load resources.</div>}
						{!isSearching && error === null && <CommandEmpty>No resources match.</CommandEmpty>}
						{resources.map((r) => (
							<CommandItem
								key={r.id}
								value={r.id}
								data-checked={r.id === currentId}
								className="h-auto min-h-7.5 py-1 text-[13px]"
								onSelect={() => {
									setOpen(false);
									void navigate(switchResourcePath(location, currentId, r.id));
								}}
							>
								<StatusGlyph glyph={resourceStatusStyle(environmentStatus(r, environmentId)?.status).glyph} />
								<span className="flex min-w-0 flex-1 flex-col gap-px">
									<span className="truncate">{r.name}</span>
									{(r.description ?? "") !== "" && (
										<span className="truncate text-[12px] text-fg3">{r.description}</span>
									)}
								</span>
								{r.id === currentId && <span className="sr-only">Current resource</span>}
							</CommandItem>
						))}
					</CommandList>
				</Command>
			</PopoverContent>
		</Popover>
	);
}

const MENU_ITEM = "min-h-7.5 gap-2 rounded-md px-2 py-1 text-[13px] whitespace-nowrap";

function MenuIcon({ children }: { children: React.ReactNode }) {
	return <span className="flex text-fg3 [&_svg]:size-[15px]">{children}</span>;
}

export function ResourceHeader({
	resource,
	environmentId,
	telemetry,
	environment,
	regions,
	warnings,
	isSettings,
	canRedeploy,
	canWrite,
	canDelete,
	rollbackTarget,
	onEvents,
	onSettings,
	onRedeploy,
	onRollback,
	onScale,
	onViewSpec,
	onDelete,
}: {
	resource: Resource;
	environmentId: string;
	telemetry: Record<"logs" | "metrics" | "traces", string | undefined>;
	environment: EnvironmentStatus | undefined;
	regions: RegionView[];
	warnings: number;
	isSettings: boolean;
	canRedeploy: boolean;
	canWrite: boolean;
	canDelete: boolean;
	rollbackTarget: Deployment | undefined;
	onEvents: () => void;
	onSettings: () => void;
	onRedeploy: () => void;
	onRollback: () => void;
	onScale: () => void;
	onViewSpec: () => void;
	onDelete: () => void;
}) {
	const [titleWidth, measureTitle] = useWidth();
	const primary = regions.find(isDeployed)?.current;
	const domain = resource.domains.find((d) => d.environmentId === environmentId);
	const writeHint = canWrite ? undefined : NEEDS_WRITE;

	return (
		<div className="flex flex-wrap items-start justify-between gap-4">
			<div className="flex min-w-0 grow basis-64 flex-col gap-2">
				<div className="flex flex-wrap items-center gap-3">
					<div className="flex items-center gap-1">
						<h1 ref={measureTitle} className="m-0 text-[28px] leading-[1.15] font-normal tracking-[-0.03em] break-all">
							{resource.name}
						</h1>
						<Switcher current={resource} environmentId={environmentId} offset={titleWidth + 4} />
					</div>
					<ResourceStatusBadge status={environment?.status} />
				</div>
				{domain !== undefined && (
					<div className="-mt-1.5 flex min-w-0 items-center gap-2">
						<a
							href={`https://${domain.domain}`}
							target="_blank"
							rel="noopener noreferrer"
							className="min-w-0 inline-flex items-center gap-1 font-mono text-[13px] text-fg2 hover:text-foreground"
						>
							<span className="truncate">{domain.domain}</span>
							<ArrowUpRightIcon aria-hidden className="size-3.5 text-fg3" />
						</a>
						<CopyButton text={`https://${domain.domain}`} name="Copy resource URL" />
					</div>
				)}
			</div>
			<div className="flex max-w-full shrink-0 flex-wrap items-center gap-2">
				<DropdownMenu>
					<DropdownMenuTrigger render={<Button variant="outline" size="sm" />}>
						<RadarIcon /> Telemetry
					</DropdownMenuTrigger>
					<DropdownMenuContent align="end">
						{(["logs", "metrics", "traces"] as const).map((view) => (
							<DropdownMenuItem
								key={view}
								disabled={telemetry[view] === undefined}
								render={<Link to={telemetry[view] ?? ""} />}
							>
								{view === "logs" ? "Logs" : view === "metrics" ? "Metrics" : "Traces"}
							</DropdownMenuItem>
						))}
					</DropdownMenuContent>
				</DropdownMenu>
				<Button variant="outline" size="sm" aria-haspopup="dialog" onClick={onEvents}>
					<BellIcon />
					Events
					{warnings > 0 && (
						<span
							aria-label={`${warnings.toString()} warnings in the last hour`}
							className="ml-0.5 inline-flex h-[18px] min-w-[18px] items-center justify-center rounded-full bg-warn-bg px-[5px] font-mono text-[11px] text-warn-fg"
						>
							{warnings}
						</span>
					)}
				</Button>
				<div className="flex items-center gap-2">
					<ToggleChip
						variant="button"
						className="h-7.5 px-2.5 text-[12.5px]"
						pressed={isSettings}
						onPressedChange={onSettings}
					>
						<Settings2Icon />
						Resource settings
					</ToggleChip>
					<DropdownMenu>
						<DropdownMenuTrigger render={<Button variant="outline" size="icon" aria-label="More actions" />}>
							<EllipsisIcon />
						</DropdownMenuTrigger>
						<DropdownMenuContent align="end" className="w-auto min-w-[180px] rounded-lg p-1">
							<DropdownMenuItem
								className={MENU_ITEM}
								disabled={!canWrite || rollbackTarget === undefined}
								title={writeHint}
								onClick={onRollback}
							>
								<MenuIcon>
									<Undo2Icon />
								</MenuIcon>
								Roll back
							</DropdownMenuItem>
							<DropdownMenuItem
								className={MENU_ITEM}
								disabled={!canRedeploy}
								title={writeHint ?? "Create a new deployment from the current one"}
								onClick={onRedeploy}
							>
								<MenuIcon>
									<RotateCwIcon />
								</MenuIcon>
								Restart
							</DropdownMenuItem>
							<DropdownMenuItem className={MENU_ITEM} onClick={onScale}>
								<MenuIcon>
									<ChevronsUpDownIcon />
								</MenuIcon>
								Scale
							</DropdownMenuItem>
							<DropdownMenuItem className={MENU_ITEM} disabled={primary === undefined} onClick={onViewSpec}>
								<MenuIcon>
									<FileCodeIcon />
								</MenuIcon>
								View spec
							</DropdownMenuItem>
							<DropdownMenuSeparator />
							<DropdownMenuItem
								className={MENU_ITEM}
								variant="destructive"
								disabled={!canDelete}
								title={canDelete ? undefined : NEEDS_ADMIN}
								onClick={onDelete}
							>
								<MenuIcon>
									<Trash2Icon />
								</MenuIcon>
								Delete resource
							</DropdownMenuItem>
						</DropdownMenuContent>
					</DropdownMenu>
				</div>
			</div>
		</div>
	);
}
