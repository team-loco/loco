import { useQuery } from "@connectrpc/connect-query";
import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { getWorkspace } from "@gen/loco/workspace/v1/workspace-WorkspaceService_connectquery";
import { useHeldRead } from "@/hooks/useHeldError";
import { NoEnvironments } from "@/components/NoEnvironments";
import { ErrorState } from "@/components/design/ErrorState";
import { Page } from "@/components/design/Page";
import { ResourceAccess } from "@/components/ResourceAccess";
import { useOrgWorkspace } from "@/context/ContextProvider";
import { useDrafts } from "@/hooks/useDrafts";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useMyScopes } from "@/hooks/useMyScopes";
import { useNow } from "@/hooks/useNow";
import { usePollingWorkspaceResources } from "@/hooks/useWorkspaceDeployments";
import { listFailure } from "@/hooks/workspace-resources";
import {
	NEW_CACHE,
	NEW_DATABASE,
	newBucketPath,
	newDatabasePath,
	newJobPath,
	newResourcePath,
	newVolumePath,
} from "@/lib/routes";
import { DashboardSkeleton } from "@/pages/dashboard/DashboardSkeleton";
import { EmptyWorkspace } from "@/pages/dashboard/EmptyWorkspace";
import { EnvironmentDashboard } from "@/pages/dashboard/EnvironmentDashboard";
import { NewResourceMenu } from "@/pages/resources/NewResourceMenu";

const NOW_TICK_MS = 60_000;
const TOTAL_POLL_MS = 15_000;

export function Dashboard() {
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const { active, isLoading: envsLoading } = useEnvironments();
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
	// A failed refresh keeps a layout being edited on screen; a workspace gone or refused takes the whole route.
	const error = useHeldRead(data);
	const editable = !scoped && data.data !== undefined;
	const failure = editable ? null : listFailure(error, scoped);
	// The widgets cover the whole workspace, so the empty state waits on the workspace total.
	const total = counted.data?.workspace?.resourceCount ?? 0;
	const { drafts } = useDrafts(orgId, workspaceId, active?.id);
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
					<DashboardSkeleton title="Resources" />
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
				<NoEnvironments />
			</Page>
		);
	}

	const empty = total === 0 && drafts.length === 0;
	return (
		<Page className="gap-6 pt-9">
			{(loading || empty) && heading}
			{loading || active === undefined ? (
				<DashboardSkeleton />
			) : empty ? (
				<EmptyWorkspace />
			) : (
				<EnvironmentDashboard
					key={active.id}
					scope={{ orgId, workspaceId, environmentId: active.id, envSlug: active.slug, envName: active.name, nowMs }}
					newResource={
						<NewResourceMenu
							serviceHref={newResourcePath(orgId, workspaceId, { env: active.slug })}
							jobHref={newJobPath(orgId, workspaceId, { env: active.slug })}
							bucketHref={newBucketPath(orgId, workspaceId, { env: active.slug })}
							volumeHref={newVolumePath(orgId, workspaceId, { env: active.slug })}
							databaseHref={newDatabasePath(orgId, workspaceId, NEW_DATABASE, { env: active.slug })}
							cacheHref={newDatabasePath(orgId, workspaceId, NEW_CACHE, { env: active.slug })}
							disabled={false}
						/>
					}
				/>
			)}
		</Page>
	);
}
