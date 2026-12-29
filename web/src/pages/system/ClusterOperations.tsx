import { retrying, useHeldError } from "@/hooks/useHeldError";
import { maybeTsMs } from "@/lib/time";
import { useQuery } from "@connectrpc/connect-query";
import { getClusterOperations } from "@gen/loco/cluster/v1/cluster-ClusterAdminService_connectquery";
import type { ClusterWorkloadAttention } from "@gen/loco/cluster/v1/cluster_pb";
import { Link } from "react-router";

import { Badge } from "@/components/design/Badge";
import { FactChips } from "@/components/design/FactChips";
import { InlineCode, InlineCodeList } from "@/components/design/InlineCode";
import { ErrorState } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { Skeleton } from "@/components/design/Skeleton";
import { problemFacts } from "@/lib/facts";
import { buildLogsPath, logsAtHref, resourcePath } from "@/lib/routes";

import { SystemTime } from "./shared";

export function workloadPath(workload: ClusterWorkloadAttention): string {
	return workload.kind === "build"
		? logsAtHref(buildLogsPath(workload.orgId, workload.workspaceId, workload.id), maybeTsMs(workload.updatedAt))
		: resourcePath(workload.orgId, workload.workspaceId, workload.resourceId, {
				env: workload.environmentSlug,
			});
}

export function ClusterOperations({ clusterId, healthMessage = "" }: { clusterId: string; healthMessage?: string }) {
	const healthIssue = healthMessage !== "";
	const health = healthIssue ? <p className="m-0 px-5 py-4 text-[13px] text-fg2">{healthMessage}</p> : null;
	const result = useQuery(getClusterOperations, { clusterId }, { refetchInterval: 30_000 });
	const error = useHeldError(result.error, retrying(result));
	if (result.isLoading && error === null)
		return (
			<Section title="Issues">
				{health}
				<Skeleton className="m-5 h-40" />
			</Section>
		);
	if (error !== null)
		return (
			<Section title="Issues">
				{health}
				<div className="p-5">
					<ErrorState
						error={error}
						what="cluster issues"
						rpc={getClusterOperations}
						onRetry={async () => await result.refetch()}
					/>
				</div>
			</Section>
		);
	const workloads = result.data?.workloads ?? [];
	return (
		<Section
			title="Issues"
			count={result.data?.hasMoreWorkloads ? "50+" : String(workloads.length + Number(healthIssue))}
		>
			{health}
			{workloads.length === 0 ? (
				!healthIssue && <p className="m-0 px-5 py-5 text-[13px] text-fg3">No issues</p>
			) : (
				<ul className="m-0 list-none divide-y divide-line p-0">
					{workloads.map((workload) => (
						<li
							key={`${workload.kind}/${workload.id}`}
							className="flex flex-wrap items-start gap-x-5 gap-y-2 px-5 py-4"
						>
							<div className="min-w-0 flex-1 basis-64">
								<Link
									to={workloadPath(workload)}
									className="text-[13.5px] font-medium underline decoration-line2 underline-offset-4 hover:decoration-current"
								>
									{workload.resourceName}
								</Link>
								<FactChips
									className="ml-2 inline-flex"
									facts={[
										{ label: "Kind", value: workload.kind },
										{ label: "Environment", value: workload.environmentSlug },
									]}
								/>
								{workload.message !== "" && (
									<p className="mt-1 mb-0 flex flex-wrap items-center gap-x-2 gap-y-1 text-[12.5px] break-words text-fg2">
										{workload.message}
										{workload.detail !== "" && <InlineCode>{workload.detail}</InlineCode>}
										<FactChips facts={problemFacts(workload.facts)} />
									</p>
								)}
								{workload.unservedDomains.length > 0 && (
									<p className="mt-1 mb-0 text-[12.5px] break-words text-fg2">
										The cluster running this region does not serve <InlineCodeList names={workload.unservedDomains} />.
									</p>
								)}
							</div>
							<Badge tone="warn" size="sm">
								{workload.status}
							</Badge>
							<SystemTime ts={workload.updatedAt} />
						</li>
					))}
				</ul>
			)}
		</Section>
	);
}
