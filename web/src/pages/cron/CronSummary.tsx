import { XIcon } from "lucide-react";
import type { CronDeploymentSpec } from "@gen/loco/deployment/v1/deployment_pb";
import type { CronSpec, EnvironmentStatus } from "@gen/loco/resource/v1/resource_pb";

import { Button } from "@/components/design/Button";
import { Notice } from "@/components/design/Notice";
import { Section } from "@/components/design/Page";
import { ResourceStatusBadge } from "@/components/design/StatusBadge";
import { NEEDS_WRITE } from "@/hooks/useMyScopes";
import { MULTI_REGION_NOTE, describeSchedule } from "@/lib/cron";
import { runsInSeveralRegions } from "@/lib/cron-form";
import { formatCpu, formatMemory, parseCpuMilli, parseMemMi } from "@/lib/quantity";
import { formatDateTime, maybeTsMs } from "@/lib/time";
import { useTimePreferences } from "@/lib/use-time-preferences";

import { OutcomeBadge } from "./OutcomeBadge";
import { durationLabel, relativeLabel, runDurationMs } from "./runs";

function Stat({ label, children, sub }: { label: string; children: React.ReactNode; sub?: React.ReactNode }) {
	return (
		<div className="flex min-w-0 flex-col gap-1">
			<dt className="text-[12.5px] text-fg3">{label}</dt>
			<dd className="m-0 flex min-w-0 flex-col gap-0.5 text-[14px]">
				{children}
				{sub !== undefined && <span className="min-w-0 truncate text-[12.5px] text-fg3">{sub}</span>}
			</dd>
		</div>
	);
}

/** The schedule, limits and size of a cron job, and each region's next and last run. */
export function CronSummary({
	config,
	version,
	environment,
	paused,
	nowMs,
	canWrite,
	canceling,
	onOpenRun,
	onCancel,
}: {
	config: CronSpec | undefined;
	version: CronDeploymentSpec | undefined;
	environment: EnvironmentStatus | undefined;
	paused: boolean;
	nowMs: number;
	canWrite: boolean;
	canceling: boolean;
	onOpenRun: (runId: string) => void;
	onCancel: (runId: string) => void;
}) {
	const pref = useTimePreferences();
	const schedule = config?.schedule ?? version?.schedule ?? "";
	const timeZone = config?.timeZone ?? version?.timeZone ?? "";
	const retries = config?.retries ?? version?.retries;
	const timeout = config?.timeoutSeconds ?? version?.timeoutSeconds;
	const sizeOf = (size: { cpu?: string | undefined; memory?: string | undefined }) =>
		`${formatCpu(parseCpuMilli(size.cpu ?? ""))}, ${formatMemory(parseMemMi(size.memory ?? ""))}`;
	const sized = config === undefined ? Object.entries(version?.regions ?? {}) : Object.entries(config.regions);
	const bySize = sized.map(([name, size]) => [name, sizeOf(size)]);
	const sameSize = new Set(bySize.map(([, size]) => size)).size <= 1;
	const regions = environment?.regions ?? [];
	const configured = Object.entries(config?.regions ?? {})
		.filter(([, target]) => target.enabled)
		.map(([name]) => name);
	const when = (ms: number) => formatDateTime(ms, false, false, pref);
	return (
		<Section title="Schedule">
			<dl className="m-0 grid grid-cols-[repeat(auto-fit,minmax(190px,1fr))] gap-x-8 gap-y-5 px-5 pb-5">
				<Stat label="Runs" sub={<span className="font-mono">{schedule}</span>}>
					{describeSchedule(schedule) === schedule ? "Custom schedule" : describeSchedule(schedule)}
				</Stat>
				<Stat label="Time zone">{timeZone === "" ? "UTC" : timeZone}</Stat>
				<Stat label="Retries">{retries === undefined ? "—" : retries.toString()}</Stat>
				<Stat label="Time limit">{timeout === undefined ? "—" : durationLabel(timeout * 1000)}</Stat>
				<Stat label="Size of a run">
					<span className="flex flex-col font-mono text-[13px]">
						{bySize.length === 0 && "—"}
						{sameSize
							? bySize[0]?.[1]
							: bySize.map(([name, size]) => (
									<span key={name}>
										{name}: {size}
									</span>
								))}
					</span>
				</Stat>
			</dl>
			{runsInSeveralRegions(configured) && (
				<div className="px-5 pb-5">
					<Notice tone="warn" title="This job runs once per region">
						{MULTI_REGION_NOTE}
					</Notice>
				</div>
			)}
			<ul aria-label="Regions" className="m-0 flex list-none flex-col p-0">
				{regions.map((region) => {
					const next = maybeTsMs(region.cron?.nextRunAt);
					const last = region.cron?.lastFinishedRun;
					const active = region.cron?.activeRun;
					const lastEnd = maybeTsMs(last?.finishedAt);
					const lastDuration = last === undefined ? undefined : runDurationMs(last, nowMs);
					return (
						<li
							key={region.region}
							className="grid grid-cols-[minmax(0,1fr)] items-center gap-x-6 gap-y-2 border-t border-line px-5 py-3 text-[13px] md:grid-cols-[120px_120px_minmax(0,1fr)_minmax(0,1fr)_auto]"
						>
							<span className="font-mono text-[12.5px]">{region.region}</span>
							<span>
								<ResourceStatusBadge status={region.status} />
							</span>
							<span className="flex min-w-0 flex-col gap-0.5">
								<span className="text-[12px] text-fg3">Next run</span>
								{paused ? (
									<span>Paused</span>
								) : next === undefined ? (
									<span className="text-fg3">—</span>
								) : (
									<span>
										{when(next)} <span className="text-fg3">{relativeLabel(next, nowMs)}</span>
									</span>
								)}
							</span>
							<span className="flex min-w-0 flex-col gap-0.5">
								<span className="text-[12px] text-fg3">Last result</span>
								{last === undefined ? (
									<span className="text-fg3">No finished run</span>
								) : (
									<button
										type="button"
										className="flex min-w-0 items-center gap-2 text-left"
										onClick={() => {
											onOpenRun(last.id);
										}}
									>
										<OutcomeBadge outcome={last.outcome} />
										<span className="truncate text-fg3">
											{lastEnd === undefined ? "" : relativeLabel(lastEnd, nowMs)}
											{lastDuration === undefined ? "" : ` · took ${durationLabel(lastDuration)}`}
										</span>
									</button>
								)}
							</span>
							<span className="flex min-w-0 items-center gap-2 justify-self-start md:justify-self-end">
								{active !== undefined && (
									<>
										<button
											type="button"
											className="flex items-center gap-2"
											onClick={() => {
												onOpenRun(active.id);
											}}
										>
											<OutcomeBadge outcome={active.outcome} />
										</button>
										<Button
											variant="outline"
											size="sm"
											disabled={!canWrite || canceling}
											title={canWrite ? undefined : NEEDS_WRITE}
											onClick={() => {
												onCancel(active.id);
											}}
										>
											<XIcon />
											Cancel run
										</Button>
									</>
								)}
							</span>
						</li>
					);
				})}
			</ul>
		</Section>
	);
}
