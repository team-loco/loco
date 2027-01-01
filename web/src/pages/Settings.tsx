import { useQuery, useTransport } from "@connectrpc/connect-query";
import { getOrg } from "@gen/loco/org/v1/org-OrgService_connectquery";
import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { Scope } from "@gen/loco/token/v1/token_pb";
import { getWorkspace } from "@gen/loco/workspace/v1/workspace-WorkspaceService_connectquery";
import type { Workspace } from "@gen/loco/workspace/v1/workspace_pb";
import { useQuery as useTanstackQuery } from "@tanstack/react-query";
import { Building2Icon, LayersIcon, UserIcon } from "lucide-react";
import { useHeldRead } from "@/hooks/useHeldError";
import { toast } from "@/lib/toast";
import { startTransition, useEffect, useState } from "react";
import { useQueryStates } from "nuqs";
import { useLocation, useNavigate, useParams } from "react-router";

import { useAuth } from "@/auth/AuthProvider";

import { ConfirmDialog } from "@/components/design/ConfirmDialog";
import { ErrorState } from "@/components/design/ErrorState";
import { Page, PageHeader } from "@/components/design/Page";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { orgMembersOptions } from "@/hooks/complete-members";
import { ResourceAccess } from "@/components/ResourceAccess";
import { useMyScopes } from "@/hooks/useMyScopes";
import { listFailure, useWorkspaceResourcesOptions } from "@/hooks/workspace-resources";
import { SETTINGS_SCOPES, settingsPath, type SettingsScope } from "@/lib/routes";

import { OrgTab } from "./settings/OrgTab";
import { PersonalTab } from "./settings/PersonalTab";
import { SETTINGS_PARAMS } from "./settings/scope";
import { SettingsSkeleton, type WorkspaceDraft, WorkspaceTab } from "./settings/WorkspaceTab";

interface Drafts {
	workspace: (WorkspaceDraft & { id: string }) | null;
	org: { id: string; name: string } | null;
	account: string | null;
}

const NO_DRAFTS: Drafts = { workspace: null, org: null, account: null };

function DirtyDot() {
	return (
		<>
			<span aria-hidden className="size-1.5 rounded-full bg-warn" />
			<span className="sr-only">(unsaved changes)</span>
		</>
	);
}

export function Settings() {
	const { orgId = "", workspaceId = "" } = useParams<{ orgId: string; workspaceId: string }>();
	const { pathname } = useLocation();
	const [{ scope: inUrl }, setParams] = useQueryStates(SETTINGS_PARAMS, { history: "replace" });
	const requested = inUrl ?? "workspace";
	const navigate = useNavigate();
	const { user } = useAuth();
	const [drafts, setDrafts] = useState<Drafts>(NO_DRAFTS);
	const [leaveTo, setLeaveTo] = useState<string | null>(null);

	const transport = useTransport();
	const scopes = useMyScopes();
	const canReadOrg = !scopes.isLoading && scopes.orgMember(orgId);
	const readsWorkspace = (id: string) => !scopes.isLoading && scopes.holds(orgId, id, Scope.READ);
	const workspaceQuery = useQuery(
		getWorkspace,
		{ workspaceId },
		{ enabled: workspaceId !== "" && readsWorkspace(workspaceId) },
	);
	const orgQuery = useQuery(getOrg, { orgId }, { enabled: orgId !== "" && canReadOrg });
	const membersQuery = useTanstackQuery({
		...orgMembersOptions(transport, orgId),
		enabled: orgId !== "" && canReadOrg,
	});
	const orgError = useHeldRead(orgQuery);
	const org = orgQuery.data?.organization;
	const users = (membersQuery.data?.members ?? []).flatMap((m) => (m.user ? [m.user] : []));
	const currentWs = workspaceQuery.data?.workspace;
	const scope = requested === "org" && !canReadOrg ? "workspace" : requested;
	useEffect(() => {
		if (pathname !== window.location.pathname) return;
		if (inUrl === scope || scopes.isLoading) return;
		if (requested !== scope)
			toast.info("Organization settings need admin access", { description: "Showing workspace settings." });
		void setParams({ scope }, { history: "replace" });
	}, [inUrl, scope, requested, scopes.isLoading, setParams, pathname]);

	const wsDraft = drafts.workspace?.id === workspaceId ? drafts.workspace : null;
	const orgDraft = drafts.org?.id === orgId ? drafts.org : null;
	const wsDirty =
		wsDraft !== null &&
		currentWs !== undefined &&
		((wsDraft.name ?? currentWs.name) !== currentWs.name ||
			(wsDraft.description ?? currentWs.description) !== currentWs.description);
	const orgDirty = orgDraft !== null && org !== undefined && orgDraft.name !== org.name;
	const accountDirty = drafts.account !== null && user !== null && drafts.account !== user.name;
	const anyDirty = wsDirty || orgDirty || accountDirty;

	// A transition keeps the current scope on screen while the Personal scope's theme stylesheets load.
	const selectScope = (next: SettingsScope) => {
		startTransition(() => {
			void setParams({ scope: next, q: null, pages: null, size: null });
		});
	};

	// Switches the page to the workspace's settings and back to its top, like a scope change.
	const openWorkspace = (w: Workspace) => {
		const to = settingsPath(orgId, w.id, "workspace");
		if (w.id !== workspaceId && anyDirty) {
			setLeaveTo(to);
			return;
		}
		if (w.id === workspaceId) selectScope("workspace");
		else void navigate(to);
		window.scrollTo({ top: 0, behavior: "instant" });
	};

	const itemClass = "h-7! min-w-0 shrink gap-1.5 px-3 text-[12.5px]";

	return (
		<Page className="gap-[22px]">
			<PageHeader title="Settings" />
			<ToggleGroup
				variant="segmented"
				aria-label="Settings for"
				className="w-max max-w-full"
				value={[scope]}
				onValueChange={(v: string[]) => {
					const next = SETTINGS_SCOPES.find((s) => s === v[0]);
					if (next !== undefined) selectScope(next);
				}}
			>
				{canReadOrg && (
					<ToggleGroupItem value="org" className={itemClass}>
						<Building2Icon className="size-[13px] shrink-0 text-fg3" />
						Organization
						{orgDirty && <DirtyDot />}
					</ToggleGroupItem>
				)}
				<ToggleGroupItem value="workspace" className={itemClass}>
					<LayersIcon className="size-[13px] shrink-0 text-fg3" />
					Workspace
					{wsDirty && <DirtyDot />}
				</ToggleGroupItem>
				<ToggleGroupItem value="personal" className={itemClass}>
					<UserIcon className="size-[13px] shrink-0 text-fg3" />
					Personal
					{accountDirty && <DirtyDot />}
				</ToggleGroupItem>
			</ToggleGroup>

			{scope === "org" && orgError !== null && (
				<ErrorState error={orgError} what="settings" rpc={getOrg} scope="role" onRetry={orgQuery.refetch} />
			)}
			{((scopes.isLoading && scope !== "personal") || (scope === "org" && orgError === null && !org)) && (
				<SettingsSkeleton />
			)}
			{!scopes.isLoading && scope === "workspace" && !readsWorkspace(workspaceId) && (
				<GrantedResources orgId={orgId} workspaceId={workspaceId} />
			)}
			{!scopes.isLoading && scope === "workspace" && readsWorkspace(workspaceId) && (
				<WorkspaceTab
					key={workspaceId}
					orgId={orgId}
					workspaceId={workspaceId}
					users={users}
					canWrite={scopes.holds(orgId, workspaceId, Scope.WRITE)}
					canAdmin={scopes.holds(orgId, workspaceId, Scope.ADMIN)}
					draft={wsDraft}
					onDraft={(d) => {
						setDrafts({ ...drafts, workspace: d === null ? null : { ...d, id: workspaceId } });
					}}
				/>
			)}
			{scope === "personal" && user !== null && (
				<PersonalTab
					user={user}
					draft={drafts.account}
					onDraft={(name) => {
						setDrafts({ ...drafts, account: name });
					}}
				/>
			)}
			{org && scope === "org" && (
				<OrgTab
					key={org.id}
					org={org}
					currentWorkspace={currentWs}
					users={users}
					canWrite={scopes.holds(org.id, "", Scope.WRITE)}
					canAdmin={scopes.holds(org.id, "", Scope.ADMIN)}
					currentWorkspaceId={workspaceId}
					memberCount={membersQuery.data?.members.length}
					draft={orgDraft?.name ?? null}
					onDraft={(name) => {
						setDrafts({ ...drafts, org: name === null ? null : { id: org.id, name } });
					}}
					onOpenWorkspace={openWorkspace}
				/>
			)}

			<ConfirmDialog
				open={leaveTo !== null}
				title="Discard unsaved changes?"
				description="The changes you made here are not saved. Leaving this page drops them."
				confirmLabel="Discard and leave"
				cancelLabel="Keep editing"
				onConfirm={() => {
					const to = leaveTo;
					setDrafts(NO_DRAFTS);
					setLeaveTo(null);
					if (to === null) return;
					void navigate(to);
					window.scrollTo({ top: 0, behavior: "instant" });
				}}
				onClose={() => {
					setLeaveTo(null);
				}}
			/>
		</Page>
	);
}

function GrantedResources({ orgId, workspaceId }: { orgId: string; workspaceId: string }) {
	const resources = useTanstackQuery(useWorkspaceResourcesOptions(workspaceId));
	const { data, isLoading, refetch } = resources;
	const error = listFailure(useHeldRead(resources), true);
	if (error !== null && data === undefined)
		return <ErrorState error={error} what="resources" rpc={listWorkspaceResources} onRetry={refetch} />;
	if (isLoading) return <SettingsSkeleton />;
	return <ResourceAccess orgId={orgId} workspaceId={workspaceId} resources={data?.resources ?? []} />;
}

export function PersonalSettings() {
	const { user } = useAuth();
	const [draft, setDraft] = useState<string | null>(null);
	return (
		<Page className="gap-[22px]">
			<PageHeader title="Settings" />
			{user !== null && <PersonalTab user={user} draft={draft} onDraft={setDraft} />}
		</Page>
	);
}
