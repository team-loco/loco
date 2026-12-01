import { useQuery } from "@connectrpc/connect-query";
import { useQuery as useTanstackQuery } from "@tanstack/react-query";
import { parseAsString, useQueryStates } from "nuqs";
import { getConfig } from "@gen/loco/config/v1/config-ConfigService_connectquery";
import { listRegions, listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";

import { ErrorState } from "@/components/design/ErrorState";
import { LimitCount, LimitedAction } from "@/components/design/LimitedAction";
import { Page, PageHeader, Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { ResourceAccess } from "@/components/ResourceAccess";

import { useOrgWorkspace } from "@/context/ContextProvider";
import { useDrafts } from "@/hooks/useDrafts";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useMyScopes } from "@/hooks/useMyScopes";
import { useNow } from "@/hooks/useNow";
import { useOrgLimits } from "@/hooks/useOrgLimits";
import { useWorkspaceResourcesOptions } from "@/hooks/workspace-resources";
import { limitReason, limitUsage } from "@/lib/limits";
import { DRAFT_PARAM, NEW_CRON, NEW_RESOURCE_PARAM, newCronPath, newResourcePath } from "@/lib/routes";
import { NewResourceMenu } from "@/pages/resources/NewResourceMenu";
import { NewCron } from "@/pages/resources/NewCron";
import { DraftSheet, NewService } from "@/pages/resources/NewService";
import { EmptyWorkspace } from "@/pages/dashboard/EmptyWorkspace";
import { ResourceTable } from "@/pages/resources/ResourceTable";
import { draftRows } from "@/pages/resources/table";

const NOW_TICK_MS = 60_000;
const TOTAL_POLL_MS = 15_000;
const SKELETON_ROWS = 6;
const RESOURCES_PARAMS = {
	[DRAFT_PARAM]: parseAsString,
	[NEW_RESOURCE_PARAM]: parseAsString,
};

export function Resources() {
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const { environments, active, isLoading: envsLoading } = useEnvironments();
	const nowMs = useNow(NOW_TICK_MS).getTime();
	const [params, setParams] = useQueryStates(RESOURCES_PARAMS);
	const orgId = activeOrgId ?? "";
	const workspaceId = activeWorkspaceId ?? "";
	const grants = useMyScopes().resourceGrants(orgId, workspaceId);
	const scoped = grants !== undefined && grants !== "workspace";
	const counted = useQuery(
		listWorkspaceResources,
		{ workspaceId, pageSize: 1, includeTotalCount: true },
		{
			enabled: grants === "workspace" && workspaceId !== "",
			refetchInterval: TOTAL_POLL_MS,
		},
	);
	const granted = useTanstackQuery({
		...useWorkspaceResourcesOptions(orgId, workspaceId),
		enabled: scoped,
	});
	const { drafts } = useDrafts(orgId, workspaceId, active?.id);
	const configQuery = useQuery(getConfig, {}, { enabled: drafts.length > 0 });
	const regionsQuery = useQuery(
		listRegions,
		{ environmentId: active?.id ?? "" },
		{ enabled: drafts.length > 0 && active !== undefined },
	);

	const data = scoped ? granted : counted;
	const loading = envsLoading || grants === undefined || data.isPending;
	const limits = useOrgLimits(orgId);
	const usage =
		loading || scoped || counted.error !== null
			? null
			: limitUsage(counted.data?.totalCount ?? 0, limits?.resourcesPerWorkspace, "resources", "workspace");
	const createBlocked = limitReason(usage);
	const total = (counted.data?.totalCount ?? 0) + drafts.length;
	const { [DRAFT_PARAM]: draftId } = params;
	const envParam = active === undefined ? {} : { env: active.slug };
	const serviceHref = newResourcePath(orgId, workspaceId, envParam);
	const cronHref = newCronPath(orgId, workspaceId, envParam);

	const body = (() => {
		if (data.error !== null) {
			return <ErrorState error={data.error} what="resources" rpc={listWorkspaceResources} onRetry={data.refetch} />;
		}
		if (loading) {
			return (
				<Section>
					<div className="flex flex-col gap-2 p-5">
						{Array.from({ length: SKELETON_ROWS }, (_, i) => (
							<Skeleton key={i} className="h-11 w-full" />
						))}
					</div>
				</Section>
			);
		}
		if (scoped)
			return <ResourceAccess orgId={orgId} workspaceId={workspaceId} resources={granted.data?.resources ?? []} />;
		if (total === 0) return <EmptyWorkspace wholeWorkspace />;
		return (
			<ResourceTable
				drafts={
					active === undefined
						? []
						: draftRows(
								drafts,
								active.id,
								configQuery.data?.serviceDefaults,
								regionsQuery.data?.regions ?? [],
								configQuery.data?.defaultRegion ?? "",
							)
				}
				environments={environments}
				active={active}
				orgId={orgId}
				workspaceId={workspaceId}
				nowMs={nowMs}
			/>
		);
	})();

	return (
		<Page>
			<PageHeader
				title={
					<>
						Resources
						{!loading && !scoped && data.error === null && <LimitCount usage={usage} />}
					</>
				}
				actions={
					<div className="flex items-center gap-2.5">
						<LimitedAction reason={createBlocked}>
							<NewResourceMenu serviceHref={serviceHref} cronHref={cronHref} disabled={createBlocked !== null} />
						</LimitedAction>
					</div>
				}
			/>
			{body}
			{params[NEW_RESOURCE_PARAM] === NEW_CRON && (
				<NewCron
					loading={envsLoading}
					orgId={orgId}
					workspaceId={workspaceId}
					env={active}
					onClose={() => {
						void setParams({ [NEW_RESOURCE_PARAM]: null });
					}}
				/>
			)}
			{params[NEW_RESOURCE_PARAM] !== null && params[NEW_RESOURCE_PARAM] !== NEW_CRON && (
				<NewService
					loading={envsLoading}
					orgId={orgId}
					workspaceId={workspaceId}
					env={active}
					onClose={() => {
						void setParams({ [NEW_RESOURCE_PARAM]: null });
					}}
					onCreated={(id) => {
						void setParams({ [NEW_RESOURCE_PARAM]: null, [DRAFT_PARAM]: id });
					}}
				/>
			)}
			{active !== undefined && <DraftSheet orgId={orgId} workspaceId={workspaceId} env={active} draftId={draftId} />}
		</Page>
	);
}
