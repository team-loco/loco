import { useQuery } from "@connectrpc/connect-query";
import { useQuery as useTanstackQuery } from "@tanstack/react-query";
import { ArrowRightIcon } from "lucide-react";
import { parseAsString, useQueryStates } from "nuqs";
import { Link } from "react-router";
import { DatabaseEngine } from "@gen/loco/database/v1/database_pb";
import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { getWorkspace } from "@gen/loco/workspace/v1/workspace-WorkspaceService_connectquery";

import { Button } from "@/components/design/Button";
import { useHeldRead } from "@/hooks/useHeldError";
import { ErrorState } from "@/components/design/ErrorState";
import { LimitCount, LimitedAction } from "@/components/design/LimitedAction";
import { ListLoading, Page, PageHeader, Section } from "@/components/design/Page";
import { ResourceAccess } from "@/components/ResourceAccess";

import { useOrgWorkspace } from "@/context/ContextProvider";
import { useDrafts } from "@/hooks/useDrafts";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useMyScopes } from "@/hooks/useMyScopes";
import { useOrgLimitsRead } from "@/hooks/useOrgLimits";
import { listFailure, useWorkspaceResourcesOptions } from "@/hooks/workspace-resources";
import { limitReason, limitUsage } from "@/lib/limits";
import {
	DRAFT_PARAM,
	NEW_BUCKET,
	NEW_CACHE,
	NEW_DATABASE,
	NEW_JOB,
	NEW_REPOSITORY,
	NEW_RESOURCE_PARAM,
	NEW_VOLUME,
	NEW_SOURCE_PARAM,
	newBucketPath,
	newDatabasePath,
	newJobPath,
	newResourcePath,
	newVolumePath,
	serviceMapPath,
} from "@/lib/routes";
import { NewResourceMenu } from "@/pages/resources/NewResourceMenu";
import { NewStorage } from "@/pages/resources/NewStorage";
import { DraftSheet, NewImageResource } from "@/pages/resources/NewService";
import type { StorageDraft } from "@/lib/drafts";
import { EmptyWorkspace } from "@/pages/dashboard/EmptyWorkspace";
import { ResourceGroups } from "@/pages/resources/ResourceGroups";

const STORAGE_KINDS = new Map<string, StorageDraft["type"]>([
	[NEW_BUCKET, "bucket"],
	[NEW_VOLUME, "volume"],
	[NEW_DATABASE, "database"],
	[NEW_CACHE, "database"],
]);
const TOTAL_POLL_MS = 15_000;
const RESOURCES_PARAMS = {
	[DRAFT_PARAM]: parseAsString,
	[NEW_RESOURCE_PARAM]: parseAsString,
	[NEW_SOURCE_PARAM]: parseAsString,
};

export function Resources() {
	const { activeOrgId, activeWorkspaceId } = useOrgWorkspace();
	const { active, isLoading: envsLoading } = useEnvironments();
	const [params, setParams] = useQueryStates(RESOURCES_PARAMS);
	const orgId = activeOrgId ?? "";
	const workspaceId = activeWorkspaceId ?? "";
	const grants = useMyScopes().resourceGrants(orgId, workspaceId);
	const scoped = grants !== undefined && grants !== "workspace";
	const counted = useQuery(
		getWorkspace,
		{ workspaceId },
		{
			enabled: grants === "workspace" && workspaceId !== "",
			refetchInterval: TOTAL_POLL_MS,
		},
	);
	const granted = useTanstackQuery({
		...useWorkspaceResourcesOptions(workspaceId),
		enabled: scoped,
	});
	const { drafts } = useDrafts(orgId, workspaceId, active?.id);

	const data = scoped ? granted : counted;
	const failure = listFailure(useHeldRead(data), scoped);
	const loading = envsLoading || grants === undefined || data.isPending;
	const limitsRead = useOrgLimitsRead(orgId);
	const limits = limitsRead.limits?.limits;
	const usage =
		loading || scoped || counted.error !== null
			? null
			: limitUsage(
					counted.data?.workspace?.resourceCount ?? 0,
					limits?.resourcesPerWorkspace,
					"resources",
					"workspace",
				);
	const createBlocked = limitReason(usage);
	const total = (counted.data?.workspace?.resourceCount ?? 0) + drafts.length;
	const { [DRAFT_PARAM]: draftId, [NEW_RESOURCE_PARAM]: newKind } = params;
	const storageType = newKind === null ? undefined : STORAGE_KINDS.get(newKind);
	const newService = newKind !== null && newKind !== NEW_JOB && storageType === undefined;
	const envParam = active === undefined ? {} : { env: active.slug };
	const serviceHref = newResourcePath(orgId, workspaceId, envParam);
	const jobHref = newJobPath(orgId, workspaceId, envParam);
	const bucketHref = newBucketPath(orgId, workspaceId, envParam);
	const volumeHref = newVolumePath(orgId, workspaceId, envParam);
	const databaseHref = newDatabasePath(orgId, workspaceId, NEW_DATABASE, envParam);
	const cacheHref = newDatabasePath(orgId, workspaceId, NEW_CACHE, envParam);

	const body = (() => {
		if (failure !== null) {
			return (
				<ErrorState
					error={failure}
					what="resources"
					rpc={scoped ? listWorkspaceResources : getWorkspace}
					onRetry={data.refetch}
				/>
			);
		}
		if (loading)
			return (
				<Section loading>
					<ListLoading />
				</Section>
			);
		if (scoped)
			return <ResourceAccess orgId={orgId} workspaceId={workspaceId} resources={granted.data?.resources ?? []} />;
		if (total === 0) return <EmptyWorkspace />;
		return <ResourceGroups orgId={orgId} workspaceId={workspaceId} />;
	})();

	return (
		<Page>
			<PageHeader
				title={
					<>
						Resources
						{!loading && !scoped && failure === null && <LimitCount usage={usage} />}
					</>
				}
				actions={
					<div className="flex items-center gap-2.5">
						<Button
							variant="outline"
							nativeButton={false}
							render={<Link to={serviceMapPath(orgId, workspaceId, active?.slug)} />}
						>
							Open map
							<ArrowRightIcon />
						</Button>
						<LimitedAction reason={createBlocked}>
							<NewResourceMenu
								serviceHref={serviceHref}
								jobHref={jobHref}
								bucketHref={bucketHref}
								volumeHref={volumeHref}
								databaseHref={databaseHref}
								cacheHref={cacheHref}
								disabled={createBlocked !== null || limitsRead.loading}
								pending={createBlocked === null && limitsRead.loading}
							/>
						</LimitedAction>
					</div>
				}
			/>
			{body}
			{storageType !== undefined && (
				<NewStorage
					key={newKind}
					type={storageType}
					cache={newKind === NEW_CACHE}
					engine={newKind === NEW_CACHE ? DatabaseEngine.REDIS : undefined}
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
			{(newService || newKind === NEW_JOB) && (
				<NewImageResource
					key={`${workspaceId}:${newService ? "service" : "job"}`}
					type={newService ? "service" : "job"}
					kind={params[NEW_SOURCE_PARAM] === NEW_REPOSITORY ? "repository" : "image"}
					onKind={(kind) => {
						void setParams({ [NEW_SOURCE_PARAM]: kind === "repository" ? NEW_REPOSITORY : null });
					}}
					loading={envsLoading}
					orgId={orgId}
					workspaceId={workspaceId}
					env={active}
					onClose={() => {
						void setParams({ [NEW_RESOURCE_PARAM]: null, [NEW_SOURCE_PARAM]: null });
					}}
					onCreated={(id) => {
						void setParams({ [NEW_RESOURCE_PARAM]: null, [NEW_SOURCE_PARAM]: null, [DRAFT_PARAM]: id });
					}}
				/>
			)}
			{active !== undefined && <DraftSheet orgId={orgId} workspaceId={workspaceId} env={active} draftId={draftId} />}
		</Page>
	);
}
