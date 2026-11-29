import { EmptyWorkspace } from "@/pages/dashboard/EmptyWorkspace";

/** Empty state for a telemetry view in a workspace with no deployed resource. */
export function NoTelemetry({ what }: { what: "Logs" | "Metrics" | "Traces" }) {
	return (
		<EmptyWorkspace
			wholeWorkspace
			title={`No ${what.toLowerCase()} yet`}
			subtitle={`${what} show up here once a resource is deployed.`}
		/>
	);
}
