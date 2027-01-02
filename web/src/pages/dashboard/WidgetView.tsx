import type { DashboardWidget } from "@gen/loco/user/v1/preferences_pb";

import { ServiceMapWidget } from "@/pages/map/ServiceMapWidget";

import { ErrorEvents } from "./ErrorEvents";
import { JobSchedule } from "./JobSchedule";
import { LatencyTile } from "./LatencyTile";
import { LogsCard } from "./LogsCard";
import { RecentBuilds } from "./RecentBuilds";
import { RecentDeployments } from "./RecentDeployments";
import { ResourceChart } from "./ResourceChart";
import { AllocatedWidget, SpendWidget, TrafficWidget } from "./Totals";
import { VolumeList } from "./VolumeList";
import type { DashboardScope } from "./widgets";

export function WidgetView({
	widget,
	scope,
	growLeft = false,
}: {
	widget: DashboardWidget;
	scope: DashboardScope;
	/** A tile at the end of its row unfolds to the left. */
	growLeft?: boolean;
}) {
	switch (widget.settings.case) {
		case "requests":
		case "errors":
			return <TrafficWidget widget={widget} scope={scope} type={widget.settings.case} growLeft={growLeft} />;
		case "bandwidthOut":
			return <TrafficWidget widget={widget} scope={scope} type="bandwidth" growLeft={growLeft} />;
		case "latency":
			return <LatencyTile widget={widget} settings={widget.settings.value} scope={scope} growLeft={growLeft} />;
		case "resourceChart":
			return <ResourceChart widget={widget} settings={widget.settings.value} scope={scope} />;
		case "logs":
			return <LogsCard widget={widget} settings={widget.settings.value} scope={scope} />;
		case "spend":
			return <SpendWidget />;
		case "allocated":
			return <AllocatedWidget scope={scope} growLeft={growLeft} />;
		case "serviceMap":
			return <ServiceMapWidget widget={widget} settings={widget.settings.value} scope={scope} />;
		case "errorEvents":
			return <ErrorEvents widget={widget} settings={widget.settings.value} scope={scope} />;
		case "deployments":
			return <RecentDeployments widget={widget} settings={widget.settings.value} scope={scope} />;
		case "builds":
			return <RecentBuilds widget={widget} settings={widget.settings.value} scope={scope} />;
		case "jobs":
			return <JobSchedule widget={widget} settings={widget.settings.value} scope={scope} />;
		case "volumes":
			return <VolumeList scope={scope} />;
		case undefined:
			return null;
	}
}
