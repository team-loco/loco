import { createContext, use } from "react";
import { Link, useLocation } from "react-router";
import type { Deployment, DeploymentBucket } from "@gen/loco/deployment/v1/deployment_pb";
import type { AllocationCoverage } from "@gen/loco/capacity/v1/capacity_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { ResourceStatus, ResourceType, type ResourceReservation } from "@gen/loco/resource/v1/resource_pb";

import { CellText } from "@/components/design/DataTable";
import { DeployMarkers } from "@/components/design/DeployMarkers";
import { Skeleton } from "@/components/design/Skeleton";
import { Sparkline } from "@/components/design/Sparkline";
import { ROLLOUT_STYLE, resourceStatusStyle } from "@/components/design/StatusBadge";
import { type Glyph, StatusGlyph } from "@/components/design/StatusGlyph";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";
import { deploymentMessage } from "@/hooks/deployment-watch";
import { deployMarkers } from "@/lib/deploy-markers";
import { deploymentImage } from "@/lib/deployment-utils";
import { DRAFT_NOTE } from "@/lib/drafts";
import { imageVersion } from "@/lib/image";
import { HOUR_MS } from "@/lib/obs-time";
import { reservationLabel } from "@/lib/reservation";
import { draftSearch, resourcePath } from "@/lib/routes";
import { formatMonthDayYear, formatRelative, readyMs } from "@/lib/time";
import { latestTraffic, trafficSeries, trafficValue, type TrafficPoint } from "@/lib/traffic";
import { cn } from "@/lib/utils";
import { useTimePreferences } from "@/lib/useTimePreferences";

import { bucketCellLabels, objectsLabel, sizeLabel } from "./bucket-row";
import type { BucketUsages } from "./useBucketUsage";
import { cellSummary, isDraftRow, regionNames, rowName, type DraftRow, type EnvCell, type ListRow } from "./table";

/** The request-rate series behind the traffic column. */
export interface TrafficCellValues {
	points: TrafficPoint[];
	/** The last hour's deployment buckets of each resource. */
	deploys: ReadonlyMap<string, DeploymentBucket[]>;
	loading: boolean;
	failed: boolean;
}

export interface ResourceCellValues {
	orgId: string;
	workspaceId: string;
	environments: Environment[];
	active: Environment | undefined;
	nowMs: number;
	creators: ReadonlyMap<string, string>;
	reservations: ReadonlyMap<string, ResourceReservation>;
	reservationCoverage: AllocationCoverage | undefined;
	reservationsLoading: boolean;
	traffic: TrafficCellValues;
	buckets: BucketUsages;
}

/** The cell values of rows that show no reservations or traffic, such as jobs and buckets. */
export function plainCells(
	base: Pick<ResourceCellValues, "orgId" | "workspaceId" | "environments" | "active" | "nowMs" | "creators">,
	buckets: BucketUsages,
): ResourceCellValues {
	return {
		...base,
		reservations: new Map(),
		reservationCoverage: undefined,
		reservationsLoading: false,
		traffic: { points: [], deploys: new Map(), loading: false, failed: false },
		buckets,
	};
}

export const ResourceCellContext = createContext<ResourceCellValues | null>(null);

export function useCells(): ResourceCellValues {
	const ctx = use(ResourceCellContext);
	if (ctx === null) throw new Error("ResourceCellContext provider missing");
	return ctx;
}

const SUMMARY_TONE: Partial<Record<Glyph, string>> = {
	spin: "text-info",
	warn: "text-warn",
	err: "text-err",
};

const MAX_PIPS = 12;

/** One pip per desired replica, filled when ready; a bar once there are too many to count. */
function ReplicaPips({ desired, ready, degraded }: { desired: number; ready: number; degraded: boolean }) {
	const fill = degraded ? "bg-warn" : "bg-foreground";
	if (desired > MAX_PIPS)
		return (
			<span
				data-slot="replica-pips"
				className="relative block h-1.5 w-[44px] overflow-hidden rounded-[3px] bg-line"
				aria-hidden="true"
			>
				<span
					className={cn("absolute inset-y-0 left-0 rounded-[3px] opacity-85", fill)}
					style={{ width: `${(Math.min(1, ready / desired) * 100).toString()}%` }}
				/>
			</span>
		);
	return (
		<span data-slot="replica-pips" className="flex shrink-0 gap-0.5" aria-hidden="true">
			{Array.from({ length: desired }, (_, i) => (
				<span
					key={i}
					className={cn("h-4 w-1.5 shrink-0 rounded-[1.5px]", i >= ready ? "ring-1 ring-line2 ring-inset" : fill)}
				/>
			))}
		</span>
	);
}

export function EnvCellView({ cell, resourceId }: { cell: EnvCell | undefined; resourceId: string }) {
	const { nowMs, buckets } = useCells();
	if (cell === undefined) return <span className="text-fg4">—</span>;
	const style = resourceStatusStyle(cell.status);
	const usage = cell.bucketRegion === undefined ? undefined : buckets.usage.get(resourceId);
	const bucket = cell.bucketRegion === undefined ? undefined : bucketCellLabels(usage, cell.bucketRegion);
	const summary = bucket?.summary ?? cellSummary(cell);
	const rollout = cell.rollout === undefined ? undefined : ROLLOUT_STYLE[cell.rollout];
	const showPips = cell.schedule === undefined && cell.bucketRegion === undefined && cell.desired > 0;
	const stored =
		usage?.sizeBytes === undefined || usage.objects === undefined
			? ""
			: `${sizeLabel(usage)} in ${objectsLabel(usage)}`;
	const tip = [
		style.label,
		rollout?.label ?? "",
		cell.note,
		stored,
		cell.deployedMs === 0 ? "" : `deployed ${formatRelative(cell.deployedMs, nowMs, { past: true })}`,
	]
		.filter((s) => s !== "")
		.join(", ");
	return (
		<Tooltip>
			<TooltipTrigger
				render={<button type="button" aria-label={`${tip}, ${summary}`} />}
				className="flex max-w-full min-w-0 flex-col items-start gap-0.5 rounded-sm text-left outline-none focus-visible:ring-2 focus-visible:ring-ring"
			>
				<span className="flex max-w-full min-w-0 items-center gap-2">
					<StatusGlyph glyph={style.glyph} />
					<span className="truncate font-mono text-[12.5px] text-foreground">
						{(bucket?.tag ?? cell.tag) === "" ? "—" : (bucket?.tag ?? cell.tag)}
					</span>
				</span>
				<span className={cn("truncate font-mono text-[11.5px]", SUMMARY_TONE[style.glyph] ?? "text-fg3")}>
					{summary}
					{rollout !== undefined && (
						<span className={SUMMARY_TONE[rollout.glyph]}>
							{", "}
							{rollout.short.toLowerCase()}
						</span>
					)}
				</span>
				{showPips &&
					cell.regionReplicas.map((r) => (
						<ReplicaPips
							key={r.region}
							desired={r.desired}
							ready={r.ready}
							degraded={cell.status === ResourceStatus.DEGRADED}
						/>
					))}
			</TooltipTrigger>
			<TooltipContent>{tip}</TooltipContent>
		</Tooltip>
	);
}

export function DraftCellView({ row }: { row: DraftRow }) {
	const desired = (row.replicas?.min ?? 0) * row.regions.length;
	return (
		<span className="flex max-w-full min-w-0 flex-col items-start gap-0.5">
			<span className="flex max-w-full min-w-0 items-center gap-2">
				<StatusGlyph glyph="draft" />
				<span className="truncate font-mono text-[12.5px] text-foreground">draft</span>
			</span>
			<span className="max-w-full truncate font-mono text-[11.5px] text-fg3">
				{cellSummary({ ready: 0, desired, regions: row.regions })}
			</span>
		</span>
	);
}

export function rowPath(row: ListRow, orgId: string, workspaceId: string, search: string): string {
	return isDraftRow(row) ? draftSearch(search, row.draft.id) : resourcePath(orgId, workspaceId, row.resource.id);
}

const TYPE_TAG: Partial<Record<ResourceType, string>> = {
	[ResourceType.JOB]: "Job",
	[ResourceType.BUCKET]: "Bucket",
};

export function NameCell({ row }: { row: ListRow }) {
	const { orgId, workspaceId } = useCells();
	const { search } = useLocation();
	const draft = isDraftRow(row);
	const tag = draft ? undefined : TYPE_TAG[row.resource.type];
	return (
		<div className="flex min-w-0 flex-col gap-0.5">
			<div className="flex min-w-0 items-center gap-2">
				<CellText
					text={rowName(row)}
					render={<Link to={rowPath(row, orgId, workspaceId, search)} />}
					className="text-[14.5px] font-medium text-foreground"
				/>
				{tag !== undefined && (
					<span
						data-slot="type-tag"
						className="inline-flex h-[18px] shrink-0 items-center rounded-[4px] px-1.5 text-[11.5px] text-fg2 shadow-[inset_0_0_0_1px_var(--line2)]"
					>
						{tag}
					</span>
				)}
			</div>
			<CellText text={draft ? DRAFT_NOTE : (row.resource.description ?? "")} className="text-[12.5px] text-fg3" />
		</div>
	);
}

export function Mono({ text }: { text: string | null }) {
	if (text === null || text === "") return <span className="text-fg4">—</span>;
	return <CellText text={text} className="font-mono text-[12px] text-fg2" />;
}

export function ReservationCell({ row, memory }: { row: ListRow; memory: boolean }) {
	const { reservations, reservationCoverage, reservationsLoading } = useCells();
	if (isDraftRow(row) || row.resource.type === ResourceType.BUCKET) return <Mono text={null} />;
	if (reservationsLoading) return <Skeleton className="h-3 w-20" />;
	const reservation = reservations.get(row.resource.id);
	if (reservation === undefined) return <Mono text="Not reported" />;
	const value = memory ? reservation.memoryBytes : reservation.cpuMillicores;
	return <Mono text={reservationLabel(value, memory, reservationCoverage)} />;
}

export function Regions({ row }: { row: ListRow }) {
	const names = regionNames(row);
	if (names.length === 0) return <span className="text-fg4">—</span>;
	return (
		<div className="flex flex-col font-mono text-[12px] leading-[1.6] text-fg2">
			{names.map((name) => (
				<span key={name}>{name}</span>
			))}
		</div>
	);
}

/** The newest loaded deployment of the selected environment; a row keeps its deployments newest first. */
function useLastDeployment(row: ListRow): Deployment | undefined {
	const { active } = useCells();
	return row.deployments.find((d) => d.environmentId === active?.id);
}

export function LastDeployCell({ row }: { row: ListRow }) {
	const last = useLastDeployment(row);
	if (isDraftRow(row)) return <Mono text={row.image} />;
	if (last === undefined) return <span className="text-fg4">—</span>;
	const message = deploymentMessage(last);
	return (
		<div className="flex min-w-0 flex-col gap-0.5">
			<CellText text={imageVersion(deploymentImage(last))} className="font-mono text-[12px]" />
			<CellText text={message !== "" ? message : "Running"} className="text-[12.5px] text-fg3" />
		</div>
	);
}

export function DeployedCell({ row }: { row: ListRow }) {
	const { nowMs } = useCells();
	const last = useLastDeployment(row);
	const deployedMs = last === undefined ? undefined : readyMs(last);
	return <>{deployedMs === undefined ? "—" : formatRelative(deployedMs, nowMs, { past: true })}</>;
}

export function TrafficCell({ row }: { row: ListRow }) {
	const { traffic, nowMs } = useCells();
	const noTraffic = isDraftRow(row) || row.resource.type === ResourceType.JOB;
	if (noTraffic) return <span className="text-fg3">—</span>;
	const { id } = row.resource;
	const idle = traffic.loading || traffic.failed;
	let rate = trafficValue(latestTraffic(traffic.points, id)?.requests, "/s");
	if (traffic.loading) rate = "…";
	else if (traffic.failed) rate = "Unavailable";
	const markers = deployMarkers(traffic.deploys.get(id) ?? [], nowMs - HOUR_MS, nowMs, nowMs);
	return (
		<span
			className="flex items-center gap-2.5"
			title={traffic.failed ? "Failed to load traffic" : "Requests per second over the last hour"}
		>
			<span className="relative min-w-0 flex-1">
				<Sparkline values={idle ? [] : trafficSeries(traffic.points, "requests", id)} className="h-6 text-fg2" />
				{!idle && <DeployMarkers markers={markers} />}
			</span>
			<span className="min-w-[62px] shrink-0 text-right font-mono text-[12px] whitespace-nowrap">{rate}</span>
		</span>
	);
}

export function Created({ ms, by }: { ms: number; by: string }) {
	const pref = useTimePreferences();
	const { creators } = useCells();
	const date = ms === 0 ? null : formatMonthDayYear(ms, pref);
	const name = creators.get(by);
	if (name === undefined) return <Mono text={date} />;
	return (
		<div className="flex min-w-0 flex-col gap-0.5">
			<CellText text={name} className="text-[13px] text-foreground" />
			<CellText text={date ?? "—"} className="font-mono text-[11.5px] text-fg3" />
		</div>
	);
}
