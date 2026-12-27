import type { DashboardWidget } from "@gen/loco/user/v1/preferences_pb";

import { ServiceMapWidget } from "@/pages/map/ServiceMapWidget";

import { ErrorEvents } from "./ErrorEvents";
import { JobSchedule } from "./JobSchedule";
import { RecentBuilds } from "./RecentBuilds";
import { RecentDeployments } from "./RecentDeployments";
import { AllocatedWidget, SpendWidget, TrafficWidget } from "./Totals";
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
		case "spend":
			return <SpendWidget />;
		case "allocated":
			return <AllocatedWidget scope={scope} growLeft={growLeft} />;
		case "serviceMap":
			return <ServiceMapWidget widget={widget} settings={widget.settings.value} scope={scope} />;
		case "errorEvents":
			return <ErrorEvents widget={widget} settings={widget.settings.value} scope={scope} />;
		case "deployments":
			// A new saved filter reopens the widget on it.
			return (
				<RecentDeployments
					key={widget.settings.value.filter}
					widget={widget}
					settings={widget.settings.value}
					scope={scope}
				/>
			);
		case "builds":
			return <RecentBuilds widget={widget} settings={widget.settings.value} scope={scope} />;
		case "jobs":
			return <JobSchedule widget={widget} settings={widget.settings.value} scope={scope} />;
		// Kept in the layout and not drawn.
		case "latency":
		case "resourceChart":
		case "logs":
		case undefined:
			return null;
	}
}
