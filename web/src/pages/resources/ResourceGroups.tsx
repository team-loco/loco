import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { listWorkspaceResources } from "@gen/loco/resource/v1/resource-ResourceService_connectquery";
import { ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { SearchXIcon, XIcon } from "lucide-react";
import type { ReactNode } from "react";

import { Button } from "@/components/design/Button";
import { EmptyState } from "@/components/design/EmptyState";
import { ErrorState } from "@/components/design/ErrorState";

import { BucketsGroup } from "./BucketRows";
import { GroupHeading } from "./GroupHeading";
import { JobsGroup } from "./JobRows";
import { ResourceList } from "./ResourceList";
import { ResourcesCard } from "./ResourcesCard";
import { shownDrafts, useResourceGroup } from "./query";
import { ALL, GROUP_PAGE_SIZES, typeOptions } from "./table";
import { useResourceView, type ResourceView } from "./useResourceView";

const GROUP_TYPES = new Set([ALL, "service", "job", "bucket"]);

function ServicesGroup({ view }: { view: ResourceView }) {
	const { query, resources, total } = useResourceGroup(
		view.listInput(ResourceType.SERVICE, GROUP_PAGE_SIZES.service),
		!view.draftsOnly,
	);
	const { orgId, workspaceId } = view.cells;
	const drafts = shownDrafts(view.drafts, view.filter);
	const loading = query.isPending && !view.draftsOnly;
	if (query.error !== null)
		return <ErrorState error={query.error} what="the services" rpc={listWorkspaceResources} onRetry={query.refetch} />;
	if (!loading && resources.length + drafts.length === 0) return null;
	return (
		<ResourceList
			view={view}
			resources={resources}
			drafts={drafts}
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
	const allTypes = type === ALL;
	const showServicesGroup = allTypes || type === "service";
	const showJobsGroup = (allTypes || type === "job") && !view.draftsOnly;
	const showBucketsGroup = (allTypes || type === "bucket") && !view.draftsOnly;
	const nothingMatches = view.matched === 0;
	return (
		<ResourcesCard
			view={view}
			title={title}
			actions={actions}
			types={typeOptions(view.facets).filter((option) => GROUP_TYPES.has(option.value))}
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
					{showServicesGroup && <ServicesGroup view={view} />}
					{showJobsGroup && <JobsGroup view={view} environment={environment} />}
					{showBucketsGroup && <BucketsGroup view={view} environment={environment} />}
				</>
			)}
		</ResourcesCard>
	);
}
