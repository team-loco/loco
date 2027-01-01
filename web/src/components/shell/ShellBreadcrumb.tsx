import { callUnaryMethod, useQuery, useTransport } from "@connectrpc/connect-query";
import { Scope } from "@gen/loco/token/v1/token_pb";
import { ArrowRightIcon } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { matchPath, NavigationType, useLocation, useNavigate, useNavigationType } from "react-router";

import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import type { Organization } from "@gen/loco/org/v1/org_pb";
import { listOrgWorkspaces } from "@gen/loco/workspace/v1/workspace-WorkspaceService_connectquery";
import type { Workspace } from "@gen/loco/workspace/v1/workspace_pb";

import { Breadcrumb, BreadcrumbItem, BreadcrumbList, BreadcrumbSeparator } from "@/components/design/Breadcrumb";
import { DropdownMenuItem } from "@/components/design/DropdownMenu";
import { withCode } from "@/components/design/InlineCode";
import { useOrgWorkspace, WORKSPACE_STORAGE_KEY } from "@/context/ContextProvider";
import { useEnvironments, useSwitchEnvironment } from "@/hooks/useEnvironment";
import { useEnvironmentCreateBlock } from "@/hooks/useEnvironmentCreateBlock";
import { useInSystem } from "@/hooks/useInSystem";
import { useMyScopes } from "@/hooks/useMyScopes";
import { useWorkspace } from "@/hooks/useWorkspace";
import { toastConnectError } from "@/lib/error-handler";
import { standardEnvironments } from "@/lib/previews";
import { orgSettingsPath, settingsPath, switchWorkspacePath, WORKSPACE_ROUTE, workspacePath } from "@/lib/routes";
import { writeStorage } from "@/lib/storage";
import { EnvironmentDialog } from "@/pages/settings/EnvironmentDialog";

import { CreateScopeDialog, type ScopeKind } from "./CreateScopeDialog";
import { ScopeSwitcher } from "./ScopeSwitcher";
import { SystemBreadcrumb } from "./SystemBreadcrumb";

// The workspace switcher lists the newest workspaces; the organization's settings list the rest.
const SWITCHER_WORKSPACES = 20;

function Slash() {
	return <BreadcrumbSeparator className="px-0.5 text-fg3 max-[760px]:px-0">/</BreadcrumbSeparator>;
}

function OrgSwitcher({ org, onCreate }: { org: Organization; onCreate: () => void }) {
	const navigate = useNavigate();
	const transport = useTransport();
	const { orgs } = useOrgWorkspace();
	const chosenRef = useRef<string>(null);
	const { key } = useLocation();
	const rewritten = useNavigationType() === NavigationType.Replace;
	// Going elsewhere drops a choice that is still opening; a page rewriting its own address does not.
	useEffect(() => {
		if (!rewritten) chosenRef.current = null;
	}, [key, rewritten]);
	useEffect(
		() => () => {
			chosenRef.current = null;
		},
		[],
	);
	const open = async ({ id, name }: Organization) => {
		chosenRef.current = id;
		try {
			const { workspaces } = await callUnaryMethod(transport, listOrgWorkspaces, { orgId: id, pageSize: 1 });
			if (chosenRef.current !== id) return;
			const first = workspaces[0];
			void navigate(first === undefined ? `/org/${id}/team` : workspacePath(id, first.id));
		} catch (err) {
			if (chosenRef.current === id) toastConnectError(err, withCode`Failed to open ${name}`);
		}
	};

	return (
		<ScopeSwitcher
			title="Switch organization"
			label={org.name}
			muted
			heading="Organizations"
			items={orgs.map((o) => ({
				id: o.id,
				name: o.name,
				active: o.id === org.id,
				onSelect: () => {
					if (o.id === org.id) chosenRef.current = null;
					else void open(o);
				},
				gear: {
					label: `Settings for ${o.name}`,
					title: "Organization settings",
					to: orgSettingsPath(o.id, null),
				},
			}))}
			create={{ label: "New organization", onSelect: onCreate }}
		/>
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
		<ScopeSwitcher
			title="Switch workspace"
			label={workspace.name}
			heading={`Workspaces in ${org.name}`}
			items={workspaces.map((w) => ({
				id: w.id,
				name: w.name,
				active: w.id === activeWorkspaceId,
				onSelect: () => {
					if (w.id === activeWorkspaceId) return;
					writeStorage(WORKSPACE_STORAGE_KEY, w.id);
					void navigate(switchWorkspacePath(pathname, search, org.id, w.id));
				},
				gear: {
					label: `Settings for ${w.name}`,
					title: "Workspace settings",
					to: settingsPath(org.id, w.id, "workspace"),
				},
			}))}
			after={
				more && (
					<DropdownMenuItem
						onClick={() => {
							void navigate(orgSettingsPath(org.id, activeWorkspaceId));
						}}
					>
						<ArrowRightIcon className="text-fg3" />
						All workspaces
					</DropdownMenuItem>
				)
			}
			create={holds(org.id, "", Scope.WRITE) ? { label: "New workspace", onSelect: onCreate } : undefined}
		/>
	);
}

function EnvironmentSwitcher({
	workspace,
	environments,
	active,
	onSelect,
	onCreate,
	onEdit,
}: {
	workspace: Workspace;
	environments: Environment[];
	active: Environment;
	onSelect: (env: Environment) => void;
	onCreate: () => void;
	onEdit: (env: Environment) => void;
}) {
	const { holds } = useMyScopes();
	const canWrite = holds(workspace.orgId, workspace.id, Scope.WRITE);
	const { blocked } = useEnvironmentCreateBlock(
		workspace.orgId,
		workspace.name,
		canWrite,
		standardEnvironments(environments).length,
	);

	return (
		<ScopeSwitcher
			title="Switch environment"
			label={active.name}
			heading="Environments"
			items={environments.map((e) => ({
				id: e.id,
				name: e.name,
				active: e.id === active.id,
				onSelect: () => {
					onSelect(e);
				},
				gear: canWrite
					? {
							label: `Edit ${e.name}`,
							title: "Edit environment",
							onClick: () => {
								onEdit(e);
							},
						}
					: undefined,
			}))}
			create={{ label: "New environment", blocked, onSelect: onCreate }}
		/>
	);
}

// Pages about the whole workspace, where an environment would mean nothing.
const ENVIRONMENTLESS_PAGES = new Set(["settings", "webhooks", "previews"]);

function WorkspaceBreadcrumb() {
	const { pathname } = useLocation();
	const { orgs, activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const { environments, active: env } = useEnvironments();
	const switchEnvironment = useSwitchEnvironment(env);
	const [creating, setCreating] = useState<ScopeKind | null>(null);
	const [editingEnv, setEditingEnv] = useState<Environment | "new" | null>(null);

	const org = orgs.find((o) => o.id === activeOrgId);
	const { workspace } = useWorkspace(activeOrgId, activeWorkspaceId);
	const hasScopeCrumb = org !== undefined || workspace !== undefined;
	const workspaceMatch = matchPath(WORKSPACE_ROUTE, pathname);
	const page = workspaceMatch?.params["*"]?.split("/")[0] ?? "";
	const showEnv = workspaceMatch !== null && !ENVIRONMENTLESS_PAGES.has(page);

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

				{showEnv && env !== undefined && workspace !== undefined && (
					<>
						{hasScopeCrumb && <Slash />}
						<EnvironmentSwitcher
							workspace={workspace}
							environments={environments}
							active={env}
							onSelect={switchEnvironment}
							onCreate={() => {
								setEditingEnv("new");
							}}
							onEdit={setEditingEnv}
						/>
					</>
				)}
			</BreadcrumbList>
			{workspace !== undefined && (
				<EnvironmentDialog
					environments={environments}
					workspaceId={workspace.id}
					workspaceName={workspace.name}
					editing={editingEnv}
					onClose={() => {
						setEditingEnv(null);
					}}
				/>
			)}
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
