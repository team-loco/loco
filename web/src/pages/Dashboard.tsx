import { useQueryState } from "nuqs";
import { useQuery } from "@connectrpc/connect-query";
import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { getWorkspace } from "@gen/loco/workspace/v1/workspace-WorkspaceService_connectquery";
import { ArrowRightIcon } from "lucide-react";
import { Link, useLocation } from "react-router";

import { Button } from "@/components/design/Button";
import { EmptyState } from "@/components/design/EmptyState";
import { NavArrow } from "@/components/design/NavArrow";
import { ErrorState } from "@/components/design/ErrorState";
import { Page, Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { ResourceAccess } from "@/components/ResourceAccess";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useDrafts } from "@/hooks/useDrafts";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useMyScopes } from "@/hooks/useMyScopes";
import { useNow } from "@/hooks/useNow";
import { usePollingWorkspaceResources } from "@/hooks/useWorkspaceDeployments";
import { listFailure } from "@/hooks/workspace-resources";
import { DRAFT_PARAM, newJobPath, newResourcePath, resourcePath, resourcesPath, settingsPath } from "@/lib/routes";
import { EmptyWorkspace } from "@/pages/dashboard/EmptyWorkspace";
import { RecentDeployments } from "@/pages/dashboard/RecentDeployments";
import { JobsSection } from "@/pages/dashboard/JobsSection";
import { ResourcesTable } from "@/pages/resources/ResourcesTable";
import { tableSearch } from "@/pages/resources/table";
import { Totals } from "@/pages/dashboard/Totals";
import { NewResourceMenu } from "@/pages/resources/NewResourceMenu";
import { DraftSheet } from "@/pages/resources/NewService";

const NOW_TICK_MS = 60_000;
const SKELETON_ROWS = 4;
const TOTAL_POLL_MS = 15_000;

function DashboardSkeleton() {
	return (
		<Section title="Resources">
			<div className="flex flex-col gap-2 p-4">
				{Array.from({ length: SKELETON_ROWS }, (_, i) => (
					<Skeleton key={i} className="h-9 w-full" />
				))}
			</div>
		</Section>
	);
}

export function Dashboard() {
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const { active, isLoading: envsLoading } = useEnvironments();
	const { search } = useLocation();
	const grants = useMyScopes().resourceGrants(activeOrgId ?? "", activeWorkspaceId ?? "");
	const nowMs = useNow(NOW_TICK_MS).getTime();

	const orgId = activeOrgId ?? "";
	const workspaceId = activeWorkspaceId ?? "";
	const scoped = grants !== undefined && grants !== "workspace";
	const counted = useQuery(
		getWorkspace,
		{ workspaceId },
		{ enabled: grants === "workspace" && active !== undefined, refetchInterval: TOTAL_POLL_MS },
	);
	const granted = usePollingWorkspaceResources(activeWorkspaceId, scoped);
	const data = scoped ? granted : counted;
	const failure = listFailure(data.error, scoped);
	// The table lists the whole workspace, so the empty state waits on the workspace total.
	const total = counted.data?.workspace?.resourceCount ?? 0;
	const { drafts } = useDrafts(orgId, workspaceId, active?.id);
	const [draftId] = useQueryState(DRAFT_PARAM);
	const hrefFor = (id: string) => resourcePath(orgId, workspaceId, id, { env: active?.slug ?? null });
	// Until grants resolve a scoped viewer is indistinguishable from a workspace reader, and the
	// workspace view queries environment-wide metrics the proxy refuses them.
	const loading = envsLoading || grants === undefined || data.isLoading;
	const heading = <h1 className="sr-only">Dashboard</h1>;

	if (failure !== null) {
		return (
			<Page>
				{heading}
				<ErrorState
					error={failure}
					what="the dashboard"
					rpc={scoped ? listWorkspaceResources : getWorkspace}
					onRetry={data.refetch}
				/>
			</Page>
		);
	}

	if (scoped) {
		return (
			<Page>
				{heading}
				{granted.isLoading ? (
					<DashboardSkeleton />
				) : (
					<ResourceAccess orgId={orgId} workspaceId={workspaceId} resources={granted.data?.resources ?? []} />
				)}
			</Page>
		);
	}

	if (!envsLoading && active === undefined) {
		return (
			<Page>
				{heading}
				<Section>
					<EmptyState title="No environments yet">
						Create one in{" "}
						<Link to={settingsPath(orgId, workspaceId, "workspace")} className="group/nav text-foreground">
							workspace settings
							<NavArrow className="ml-1 inline-block" />
						</Link>{" "}
						to start deploying.
					</EmptyState>
				</Section>
			</Page>
		);
	}

	return (
		<Page className="gap-14 pt-9">
			{heading}
			{loading || active === undefined ? (
				<DashboardSkeleton />
			) : total === 0 && drafts.length === 0 ? (
				<EmptyWorkspace />
			) : (
				<>
					<Totals
						actions={
							<NewResourceMenu
								serviceHref={newResourcePath(orgId, workspaceId, { env: active.slug })}
								jobHref={newJobPath(orgId, workspaceId, { env: active.slug })}
								disabled={false}
							/>
						}
						orgId={orgId}
						workspaceId={workspaceId}
						environmentId={active.id}
						envName={active.slug}
						hrefFor={hrefFor}
						nowMs={nowMs}
					/>
					<div className="flex flex-col gap-3">
						<ResourcesTable orgId={orgId} workspaceId={workspaceId} title="Resources" />
						<Button
							variant="outline"
							size="sm"
							className="self-end"
							nativeButton={false}
							render={<Link to={`${resourcesPath(orgId, workspaceId)}${tableSearch(search)}`} />}
						>
							View all
							<ArrowRightIcon />
						</Button>
					</div>
					<JobsSection
						key={active.id}
						orgId={orgId}
						workspaceId={workspaceId}
						environmentId={active.id}
						envName={active.slug}
						nowMs={nowMs}
					/>
					<RecentDeployments
						orgId={orgId}
						workspaceId={workspaceId}
						environmentId={active.id}
						envSlug={active.slug}
						envName={active.name}
						nowMs={nowMs}
					/>
				</>
			)}
			{active !== undefined && <DraftSheet orgId={orgId} workspaceId={workspaceId} env={active} draftId={draftId} />}
		</Page>
	);
}
