import { useParams } from "react-router";
import { ErrorCard } from "@/components/ErrorCard";
import { Page, PageLoading } from "@/components/design/Page";
import { notFound } from "@/lib/not-found";
import { InstallationObsProvider } from "../observability/context";
import { EventsView } from "../observability/EventsView";
import { useFleet } from "./shared";

export function SystemClusterEvents() {
	const { clusterId = "" } = useParams();
	const fleet = useFleet();
	if (fleet.isLoading) return <PageLoading />;
	if (fleet.error !== null) return <ErrorCard error={fleet.error} fallbackMessage="Failed to load the cluster" />;
	const cluster = fleet.clusters.find((item) => item.id === clusterId);
	if (cluster === undefined) notFound();
	return (
		<Page className="max-w-[1440px] gap-4">
			<InstallationObsProvider view="events">
				<EventsView clusterId={cluster.id} />
			</InstallationObsProvider>
		</Page>
	);
}
