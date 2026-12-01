import { ServerIcon } from "lucide-react";

import { ErrorCard } from "@/components/ErrorCard";
import { EmptyState } from "@/components/design/EmptyState";
import { Page, PageHeader, PageLoading, Section } from "@/components/design/Page";
import { pluralize } from "@/lib/format";
import { regionGroups } from "@/lib/system";

import { ClusterTable } from "./ClusterTable";
import { useFleet } from "./shared";

export function SystemOverview() {
	const fleet = useFleet();
	if (fleet.isLoading) return <PageLoading />;
	if (fleet.error !== null) {
		return <ErrorCard error={fleet.error} fallbackMessage="Failed to load the clusters" minHeight="min-h-48" />;
	}
	const groups = regionGroups(fleet.clusters.filter((c) => c.removedAt === undefined));
	return (
		<Page>
			<PageHeader title="Overview" />
			{groups.length === 0 ? (
				<Section>
					<EmptyState icon={<ServerIcon />} title="No clusters" />
				</Section>
			) : (
				<>
					{groups.map((group) => (
						<Section
							key={group.region}
							title={<span className="font-mono">{group.region}</span>}
							count={pluralize(group.clusters.length, "cluster")}
						>
							<ClusterTable
								rows={group.clusters}
								apiVersion={fleet.apiVersion}
								canChange={false}
								label={`Clusters in ${group.region}`}
							/>
						</Section>
					))}
				</>
			)}
		</Page>
	);
}
