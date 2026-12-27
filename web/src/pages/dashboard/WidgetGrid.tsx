import { cn } from "@/lib/utils";
import { ServiceMapWidget } from "@/pages/map/ServiceMapWidget";

import { ErrorEvents } from "./ErrorEvents";
import { JobSchedule } from "./JobSchedule";
import { RecentBuilds } from "./RecentBuilds";
import { RecentDeployments } from "./RecentDeployments";
import { AllocatedWidget, Overview, SpendWidget, TrafficWidget } from "./Totals";
import { widgetRuns, type DashboardScope, type Widget, type WidgetType } from "./widgets";

function WidgetView({ type, scope }: { type: WidgetType; scope: DashboardScope }) {
	switch (type) {
		case "requests":
		case "errors":
		case "bandwidth":
			return <TrafficWidget scope={scope} type={type} />;
		case "spend":
			return <SpendWidget />;
		case "allocated":
			return <AllocatedWidget scope={scope} />;
		case "serviceMap":
			return <ServiceMapWidget scope={scope} />;
		case "errorEvents":
			return <ErrorEvents scope={scope} />;
		case "deployments":
			return <RecentDeployments scope={scope} />;
		case "builds":
			return <RecentBuilds scope={scope} />;
		case "jobs":
			return <JobSchedule scope={scope} />;
	}
}

/** How a half-width widget shares its row: beside each other the map takes three fifths and the error events two. */
const HALF_WIDTH: Partial<Record<WidgetType, string>> = {
	serviceMap: "min-w-[min(420px,100%)] flex-[3_1_0]",
	errorEvents: "min-w-[min(320px,100%)] flex-[2_1_0]",
};

/** The widgets in their order: totals share the Overview section, and a half-width widget with no neighbour fills its row. */
export function WidgetGrid({ widgets, scope }: { widgets: readonly Widget[]; scope: DashboardScope }) {
	return widgetRuns(widgets).map((run) => {
		const key = run.widgets[0]!.type;
		if (run.size === "quarter")
			return (
				<Overview key={key} scope={scope}>
					{run.widgets.map((widget) => (
						<WidgetView key={widget.type} type={widget.type} scope={scope} />
					))}
				</Overview>
			);
		return (
			<div key={key} className="flex flex-wrap items-start gap-x-6 gap-y-14">
				{run.widgets.map((widget) => (
					<div
						key={widget.type}
						// A half widget's header is as tall as one with a button, so the cards beside each other line up.
						className={
							run.size === "half"
								? cn("[&>section>div:first-child]:min-h-9", HALF_WIDTH[widget.type] ?? "min-w-0 flex-[1_1_420px]")
								: "w-full min-w-0"
						}
					>
						<WidgetView type={widget.type} scope={scope} />
					</div>
				))}
			</div>
		);
	});
}
