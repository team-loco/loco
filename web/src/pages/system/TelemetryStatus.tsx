import { useQuery } from "@connectrpc/connect-query";
import { getTelemetryStatus } from "@gen/loco/observability/v1/observability-ObservabilityService_connectquery";
import { Link } from "react-router";

import { Button } from "@/components/design/Button";
import { StatusBadge, type StatusStyle } from "@/components/design/StatusBadge";
import { getErrorMessage } from "@/lib/error-handler";

import { SystemTime } from "./shared";

/** This direct storage check still reports failures when logs, metrics and traces cannot load. */
export function TelemetryStatus() {
	const result = useQuery(getTelemetryStatus, {}, { refetchInterval: 30_000 });
	const status = result.data;
	let style: StatusStyle = { glyph: "ok", label: "Available" };
	let message = status?.message ?? "Checking ClickHouse…";
	if (result.isLoading) style = { glyph: "spin", label: "Checking" };
	else if (result.error !== null) {
		style = { glyph: "err", label: "Check failed" };
		message = getErrorMessage(result.error, "The storage health check failed");
	} else if (!status?.available) style = { glyph: "err", label: "Unavailable" };
	return (
		<section aria-label="Telemetry storage" className="rounded-card border border-line bg-panel px-5 py-3">
			<div className="flex flex-wrap items-center gap-x-3 gap-y-2">
				<h2 className="m-0 text-[13.5px] font-medium">Telemetry storage</h2>
				<span className="text-[12.5px] text-fg2">ClickHouse</span>
				<StatusBadge {...style} />
				{status !== undefined && status.storageErrorCode !== 0 && (
					<code className="text-[12px] text-bad-fg">Code {status.storageErrorCode}</code>
				)}
				{status?.checkedAt !== undefined && (
					<span className="text-[12px] text-fg3">
						Checked <SystemTime ts={status.checkedAt} />
					</span>
				)}
			</div>
			<div className="mt-2 flex items-baseline gap-3">
				<p className="m-0 min-w-0 grow break-words text-[12.5px] text-fg2">{message}</p>
				<Button
					variant="ghost"
					size="sm"
					nativeButton={false}
					render={<Link to="/system/logs?q=%40component%3Aloco-api" />}
					className="shrink-0"
				>
					View logs
				</Button>
			</div>
		</section>
	);
}
