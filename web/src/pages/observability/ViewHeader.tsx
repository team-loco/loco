import type { ComponentProps, ReactNode } from "react";
import { RefreshCwIcon } from "lucide-react";

import { Button } from "@/components/design/Button";
import { PageHeader } from "@/components/design/Page";
import { PageTitle } from "@/components/PageTitle";
import type { ObservabilityView } from "@/lib/routes";
import { cn } from "@/lib/utils";

import { useObs } from "./context";
import { TimePicker, type LiveButton } from "./Toolbar";

export function viewTitle(view: ObservabilityView): string {
	switch (view) {
		case "logs":
			return "Logs";
		case "metrics":
			return "Metrics";
		case "traces":
			return "Traces";
		case "events":
			return "Events";
	}
}

export function ViewHeader({
	actions,
	live,
	refresh = "enabled",
}: {
	actions?: ReactNode;
	live?: ComponentProps<typeof LiveButton> | undefined;
	refresh?: "enabled" | "disabled" | "hidden";
}) {
	const { view, refreshing, refresh: onRefresh } = useObs();
	return (
		<>
			<PageTitle title={viewTitle(view)} />
			<PageHeader
				title={viewTitle(view)}
				actions={
					<div className="flex flex-wrap items-center gap-2">
						<TimePicker live={live} />
						{refresh !== "hidden" && (
							<Button
								variant="outline"
								size="icon"
								className="size-8"
								aria-label="Refresh"
								title="Refresh"
								disabled={refreshing || refresh === "disabled"}
								onClick={onRefresh}
							>
								<RefreshCwIcon className={cn(refreshing && "animate-spin motion-reduce:animate-none")} />
							</Button>
						)}
						{actions}
					</div>
				}
			/>
		</>
	);
}
