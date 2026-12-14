import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { SearchXIcon, XIcon } from "lucide-react";
import { useEffect, type ReactNode } from "react";

import { Button } from "@/components/design/Button";
import { EmptyState } from "@/components/design/EmptyState";

import { ErrorState } from "@/components/design/ErrorState";

import { BucketsGroup } from "./BucketRows";
import { GroupHeading } from "./GroupHeading";
import { GroupPager } from "./GroupPager";
import { JobsGroup } from "./JobRows";
import { ResourceList } from "./ResourceList";
import { ResourcesCard } from "./ResourcesCard";
import { shownDrafts, useResourceGroup, type ResourceGroup } from "./query";
import { ALL, GROUP_PAGE_SIZES, typeOptions, type DraftRow } from "./table";
import { useResourceView, type ResourceView } from "./useResourceView";

const GROUP_TYPES = new Set([ALL, "service", "job", "bucket"]);

function ServicesGroup({ view, group, drafts }: { view: ResourceView; group: ResourceGroup; drafts: DraftRow[] }) {
	const { query, resources, total } = group;
	const { orgId, workspaceId } = view.cells;
	const loading = query.isPending && !view.draftsOnly;
	const firstPage = group.pager.page === 0;
	if (query.error !== null)
		return <ErrorState error={query.error} what="the services" rpc={listWorkspaceResources} onRetry={query.refetch} />;
	if (!loading && resources.length + drafts.length === 0) return null;
	return (
		<>
			<ResourceList
				view={view}
				resources={resources}
				drafts={firstPage ? drafts : []}
				ready={query.isSuccess}
				loading={loading}
				label="Services"
				nameHeader="Service"
				heading={
					<GroupHeading
						kind="service"
						count={loading ? undefined : (total ?? 0) + drafts.length}
						orgId={orgId}
						workspaceId={workspaceId}
					/>
				}
			/>
			<GroupPager group={group} defaultSize={GROUP_PAGE_SIZES.service} extra={firstPage ? drafts.length : 0} />
		</>
	);
}

/** The dashboard's card of services, jobs and buckets, each group listing its own first page of the resources the card's filters match. */
export function ResourceGroups({
	orgId,
	workspaceId,
	environment,
	title,
	actions,
}: {
	orgId: string;
	workspaceId: string;
	environment: Environment;
	title: string;
	actions?: ReactNode;
}) {
	const view = useResourceView(orgId, workspaceId);
	const { type } = view.filter;
	const { setState } = view;
	const stalePage = view.state.page.length > 0;
	useEffect(() => {
		if (stalePage) void setState({ page: null });
	}, [stalePage, setState]);
	const showServicesGroup = type === ALL || type === "service";
	const showJobsGroup = (type === ALL || type === "job") && !view.draftsOnly;
	const showBucketsGroup = type === ALL || type === "bucket";
	const services = useResourceGroup(
		view.listInput(ResourceType.SERVICE, GROUP_PAGE_SIZES.service),
		showServicesGroup && !view.draftsOnly,
		GROUP_PAGE_SIZES.service,
	);
	const jobs = useResourceGroup(
		view.listInput(ResourceType.JOB, GROUP_PAGE_SIZES.job),
		showJobsGroup,
		GROUP_PAGE_SIZES.job,
	);
	const buckets = useResourceGroup(
		view.listInput(ResourceType.BUCKET, GROUP_PAGE_SIZES.bucket),
		showBucketsGroup && !view.draftsOnly,
		GROUP_PAGE_SIZES.bucket,
	);
	const drafts = shownDrafts(view.drafts, view.filter);
	const serviceDrafts = drafts.filter((row) => row.draft.type === "service");
	const bucketDrafts = drafts.filter((row) => row.draft.type === "bucket");
	const listed = [
		showServicesGroup && !view.draftsOnly && services,
		showJobsGroup && jobs,
		showBucketsGroup && !view.draftsOnly && buckets,
	].filter((group) => group !== false);
	const loading = listed.some((group) => group.query.isPending);
	const failed = listed.some((group) => group.query.error !== null);
	const rowCount = listed.reduce((sum, group) => sum + group.resources.length, drafts.length);
	const count = listed.reduce((sum, group) => sum + (group.total ?? 0), drafts.length);
	const nothingMatches = !loading && !failed && rowCount === 0;
	return (
		<ResourcesCard
			view={view}
			title={title}
			count={loading ? undefined : count}
			actions={actions}
			types={typeOptions(view.facets).filter((option) => GROUP_TYPES.has(option.value) || option.value === type)}
		>
			{nothingMatches && (
				<EmptyState
					icon={<SearchXIcon />}
					title="No resources match"
					query={view.filter.query.trim()}
					action={
						view.hasFilters && (
							<Button variant="outline" onClick={view.clearFilters}>
								<XIcon />
								Clear filters
							</Button>
						)
					}
				/>
			)}
			{!nothingMatches && (
				<>
					{showServicesGroup && <ServicesGroup view={view} group={services} drafts={serviceDrafts} />}
					{showJobsGroup && <JobsGroup view={view} environment={environment} group={jobs} />}
					{showBucketsGroup && (
						<BucketsGroup view={view} environment={environment} group={buckets} drafts={bucketDrafts} />
					)}
				</>
			)}
		</ResourcesCard>
	);
}
