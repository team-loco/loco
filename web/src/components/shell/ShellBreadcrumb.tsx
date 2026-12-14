import { callUnaryMethod, useQuery, useTransport } from "@connectrpc/connect-query";
import {
	ArrowRightIcon,
	CheckIcon,
	ChevronDownIcon,
	ChevronsUpDownIcon,
	PlusIcon,
	SettingsIcon,
	Settings2Icon,
} from "lucide-react";
import { useState, type ReactNode } from "react";
import { Link, matchPath, useLocation, useNavigate } from "react-router";

import type { Organization } from "@gen/loco/org/v1/org_pb";
import { Scope } from "@gen/loco/token/v1/token_pb";
import { listOrgWorkspaces } from "@gen/loco/workspace/v1/workspace-WorkspaceService_connectquery";
import type { Workspace } from "@gen/loco/workspace/v1/workspace_pb";

import { Breadcrumb, BreadcrumbItem, BreadcrumbList, BreadcrumbSeparator } from "@/components/design/Breadcrumb";
import {
	DropdownMenu,
	DropdownMenuContent,
	DropdownMenuGroup,
	DropdownMenuItem,
	DropdownMenuLabel,
	DropdownMenuSeparator,
	DropdownMenuTrigger,
} from "@/components/design/DropdownMenu";
import { useOrgWorkspace, WORKSPACE_STORAGE_KEY } from "@/context/ContextProvider";
import { writeStorage } from "@/lib/storage";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useMyScopes } from "@/hooks/useMyScopes";
import { useWorkspace } from "@/hooks/useWorkspace";
import { orgSettingsPath, settingsPath, switchWorkspacePath, WORKSPACE_ROUTE, workspacePath } from "@/lib/routes";
import { useInSystem } from "@/hooks/useInSystem";
import { cn } from "@/lib/utils";

import { SystemBreadcrumb } from "./SystemBreadcrumb";
import { CreateScopeDialog, type ScopeKind } from "./CreateScopeDialog";

// The workspace switcher lists the newest workspaces; the organization's settings list the rest.
const SWITCHER_WORKSPACES = 20;

const TRIGGER =
	"flex h-6.5 min-w-0 items-center gap-[5px] rounded-[5px] px-1.5 -mx-0.5 max-[760px]:gap-0.5 max-[760px]:px-1 font-mono text-[12.5px] whitespace-nowrap text-foreground outline-none transition-colors duration-150 ease-out hover:bg-panel focus-visible:bg-panel aria-expanded:bg-panel";

function Slash() {
	return <BreadcrumbSeparator className="px-0.5 text-fg3 max-[760px]:px-0">/</BreadcrumbSeparator>;
}

function EnvSwitcher({ children, label }: { children: ReactNode; label: string }) {
	return (
		<BreadcrumbItem className="min-w-0">
			<DropdownMenu>
				<DropdownMenuTrigger title="Switch environment" className={cn(TRIGGER, "max-w-[220px]")}>
					<span className="truncate">{label}</span>
					<ChevronDownIcon className="size-3.5 shrink-0 text-fg3 max-[760px]:size-3" />
				</DropdownMenuTrigger>
				<DropdownMenuContent className="w-[240px]" align="start" sideOffset={6} alignOffset={-4}>
					<DropdownMenuGroup>
						<DropdownMenuLabel>Environments</DropdownMenuLabel>
						{children}
					</DropdownMenuGroup>
				</DropdownMenuContent>
			</DropdownMenu>
		</BreadcrumbItem>
	);
}

function OrgSwitcher({ org, onCreate }: { org: Organization; onCreate: () => void }) {
	const navigate = useNavigate();
	const transport = useTransport();
	const { orgs } = useOrgWorkspace();
	const open = async (orgId: string) => {
		const { workspaces } = await callUnaryMethod(transport, listOrgWorkspaces, { orgId, pageSize: 1 });
		const first = workspaces[0];
		void navigate(first === undefined ? `/org/${orgId}/team` : workspacePath(orgId, first.id));
	};

	return (
		<BreadcrumbItem className="min-w-0">
			<DropdownMenu>
				<DropdownMenuTrigger title="Switch organization" className={cn(TRIGGER, "max-w-[220px]")}>
					<span className="truncate text-fg3">{org.name}</span>
					<ChevronsUpDownIcon className="size-3.5 shrink-0 text-fg3 max-[760px]:size-3" />
				</DropdownMenuTrigger>
				<DropdownMenuContent className="w-[248px]" align="start" sideOffset={6} alignOffset={-4}>
					<DropdownMenuGroup>
						<DropdownMenuLabel>Organizations</DropdownMenuLabel>
						{orgs.map((o) => (
							<DropdownMenuGroup
								key={o.id}
								aria-label={o.name}
								className="group/org relative flex items-center rounded-lg hover:bg-panel focus-within:bg-panel dark:hover:bg-panel2 dark:focus-within:bg-panel2"
							>
								<DropdownMenuItem
									className="min-w-0 flex-1 pr-9"
									onClick={() => {
										if (o.id !== org.id) void open(o.id);
									}}
								>
									<span className="flex-1 truncate">{o.name}</span>
									{o.id === org.id && (
										<CheckIcon className="absolute right-2.5 size-3.5 group-hover/org:opacity-0 group-focus-within/org:opacity-0 pointer-coarse:opacity-0" />
									)}
								</DropdownMenuItem>
								<DropdownMenuItem
									render={<Link to={orgSettingsPath(o.id, null)} />}
									aria-label={`Settings for ${o.name}`}
									title="Organization settings"
									className="absolute right-0 px-2.5 text-fg3 opacity-0 group-hover/org:opacity-100 group-focus-within/org:opacity-100 pointer-coarse:opacity-100"
								>
									<SettingsIcon className="size-3.5" />
								</DropdownMenuItem>
							</DropdownMenuGroup>
						))}
					</DropdownMenuGroup>
					<DropdownMenuSeparator />
					<DropdownMenuItem onClick={onCreate}>
						<PlusIcon className="text-fg3" />
						New organization
					</DropdownMenuItem>
				</DropdownMenuContent>
			</DropdownMenu>
		</BreadcrumbItem>
	);
}

function WorkspaceSwitcher({
	org,
	workspace,
	onCreate,
}: {
	org: Organization;
	workspace: Workspace;
	onCreate: () => void;
}) {
	const { pathname, search } = useLocation();
	const navigate = useNavigate();
	const { activeWorkspaceId } = useOrgWorkspace();
	const { holds } = useMyScopes();
	const listed = useQuery(listOrgWorkspaces, { orgId: org.id, pageSize: SWITCHER_WORKSPACES });
	const newest = listed.data?.workspaces ?? [];
	const workspaces = newest.some((w) => w.id === workspace.id) ? newest : [workspace, ...newest];
	const more = (listed.data?.nextPageToken ?? "") !== "";

	return (
		<BreadcrumbItem className="min-w-0">
			<DropdownMenu>
				<DropdownMenuTrigger title="Switch workspace" className={cn(TRIGGER, "max-w-[220px]")}>
					<span className="truncate">{workspace.name}</span>
					<ChevronsUpDownIcon className="size-3.5 shrink-0 text-fg3 max-[760px]:size-3" />
				</DropdownMenuTrigger>
				<DropdownMenuContent className="w-[248px]" align="start" sideOffset={6} alignOffset={-4}>
					<DropdownMenuGroup>
						<DropdownMenuLabel className="truncate">Workspaces in {org.name}</DropdownMenuLabel>
						{workspaces.map((w) => (
							<DropdownMenuGroup
								key={w.id}
								aria-label={w.name}
								className="group/ws relative flex items-center rounded-lg hover:bg-panel focus-within:bg-panel dark:hover:bg-panel2 dark:focus-within:bg-panel2"
							>
								<DropdownMenuItem
									className="min-w-0 flex-1 pr-9"
									onClick={() => {
										if (w.id === activeWorkspaceId) return;
										writeStorage(WORKSPACE_STORAGE_KEY, w.id);
										void navigate(switchWorkspacePath(pathname, search, org.id, w.id));
									}}
								>
									<span className="flex-1 truncate">{w.name}</span>
									{w.id === activeWorkspaceId && (
										<CheckIcon className="absolute right-2.5 size-3.5 group-hover/ws:opacity-0 group-focus-within/ws:opacity-0 pointer-coarse:opacity-0" />
									)}
								</DropdownMenuItem>
								<DropdownMenuItem
									render={<Link to={settingsPath(org.id, w.id, "workspace")} />}
									aria-label={`Settings for ${w.name}`}
									title="Workspace settings"
									className="absolute right-0 px-2.5 text-fg3 opacity-0 group-hover/ws:opacity-100 group-focus-within/ws:opacity-100 pointer-coarse:opacity-100"
								>
									<SettingsIcon className="size-3.5" />
								</DropdownMenuItem>
							</DropdownMenuGroup>
						))}
					</DropdownMenuGroup>
					{more && (
						<DropdownMenuItem
							onClick={() => {
								void navigate(orgSettingsPath(org.id, activeWorkspaceId));
							}}
						>
							<ArrowRightIcon className="text-fg3" />
							All workspaces
						</DropdownMenuItem>
					)}
					{holds(org.id, "", Scope.WRITE) && (
						<>
							<DropdownMenuSeparator />
							<DropdownMenuItem onClick={onCreate}>
								<PlusIcon className="text-fg3" />
								New workspace
							</DropdownMenuItem>
						</>
					)}
				</DropdownMenuContent>
			</DropdownMenu>
		</BreadcrumbItem>
	);
}

function WorkspaceBreadcrumb() {
	const { pathname } = useLocation();
	const { orgs, activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const { environments, active: env, setActive: setEnv } = useEnvironments();
	const [creating, setCreating] = useState<ScopeKind | null>(null);

	const org = orgs.find((o) => o.id === activeOrgId);
	const { workspace } = useWorkspace(activeOrgId, activeWorkspaceId);
	const hasScopeCrumb = org !== undefined || workspace !== undefined;
	const inWorkspace = matchPath(WORKSPACE_ROUTE, pathname) !== null;
	const showEnv = inWorkspace && !pathname.endsWith("/settings") && !pathname.endsWith("/webhooks");

	return (
		<Breadcrumb className="min-w-0 flex-auto overflow-hidden min-[761px]:flex-1 min-[761px]:basis-0">
			<BreadcrumbList>
				{org !== undefined && (
					<>
						<OrgSwitcher
							org={org}
							onCreate={() => {
								setCreating("org");
							}}
						/>
						{workspace !== undefined && (
							<>
								<Slash />
								<WorkspaceSwitcher
									org={org}
									workspace={workspace}
									onCreate={() => {
										setCreating("workspace");
									}}
								/>
							</>
						)}
					</>
				)}

				{org === undefined && workspace !== undefined && (
					<BreadcrumbItem className="min-w-0">
						<span className="truncate px-2 font-mono text-[12.5px] text-fg3">
							{workspace.orgName} / {workspace.name}
						</span>
					</BreadcrumbItem>
				)}

				{showEnv && env !== undefined && (
					<>
						{hasScopeCrumb && <Slash />}
						<EnvSwitcher label={env.name}>
							{environments.map((e) => (
								<DropdownMenuItem
									key={e.id}
									onClick={() => {
										setEnv(e);
									}}
								>
									<span className="flex-1 truncate font-mono text-[12.5px]">{e.name}</span>
									<CheckIcon className={cn("size-3.5", e.id !== env.id && "invisible")} />
								</DropdownMenuItem>
							))}
							{activeOrgId !== null && activeWorkspaceId !== null && (
								<>
									<DropdownMenuSeparator />
									<DropdownMenuItem
										render={<Link to={settingsPath(activeOrgId, activeWorkspaceId, "workspace")} />}
										className="text-[13px] text-fg2"
									>
										<Settings2Icon className="text-fg3" />
										Manage environments
									</DropdownMenuItem>
								</>
							)}
						</EnvSwitcher>
					</>
				)}
			</BreadcrumbList>
			<CreateScopeDialog
				kind={creating}
				onOpenChange={(open) => {
					if (!open) setCreating(null);
				}}
			/>
		</Breadcrumb>
	);
}

export function ShellBreadcrumb() {
	return useInSystem() ? <SystemBreadcrumb /> : <WorkspaceBreadcrumb />;
}
