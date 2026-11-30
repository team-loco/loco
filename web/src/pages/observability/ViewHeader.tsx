import type { ReactNode } from "react";
import { RefreshCwIcon } from "lucide-react";

import { PageHeader } from "@/components/design/Page";
import { PageTitle } from "@/components/PageTitle";
import type { ObservabilityView } from "@/lib/routes";

import { Button } from "@/components/design/Button";
import { cn } from "@/lib/utils";

import { useObs } from "./context";
import { TimePicker, type LiveControl } from "./Toolbar";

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
	onRefresh,
	fetching = false,
}: {
	actions?: ReactNode;
	live?: LiveControl;
	onRefresh?: () => void;
	fetching?: boolean;
}) {
	const { view } = useObs();
	return (
		<>
			<PageTitle title={viewTitle(view)} />
			<PageHeader
				title={viewTitle(view)}
				actions={
					<div className="flex flex-wrap items-center gap-2">
						<TimePicker live={live} />
						{onRefresh !== undefined && (
							<Button
								variant="outline"
								size="icon"
								className="size-8"
								aria-label="Refresh"
								title="Refresh"
								disabled={fetching}
								onClick={onRefresh}
							>
								<RefreshCwIcon className={cn(fetching && "animate-spin motion-reduce:animate-none")} />
							</Button>
						)}
						{actions}
					</div>
				}
			/>
		</>
	);
}
