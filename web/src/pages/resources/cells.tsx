import { createContext, use, type ReactNode } from "react";
import { ImageRef } from "@/components/design/ImageRef";
import { Link, useLocation } from "react-router";
import type { JobRun } from "@gen/loco/deployment/v1/job_pb";
import type { DeploymentBucket } from "@gen/loco/deployment/v1/deployment_pb";
import type { AllocationCoverage } from "@gen/loco/capacity/v1/capacity_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { ResourceType, type ResourceReservation } from "@gen/loco/resource/v1/resource_pb";

import { CellText } from "@/components/design/DataTable";
import { DeployMarkers } from "@/components/design/DeployMarkers";
import { Skeleton } from "@/components/design/Skeleton";
import { Sparkline } from "@/components/design/Sparkline";
import { StatusBadge } from "@/components/design/StatusBadge";
import { Unavailable } from "@/components/design/Unavailable";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";
import { deployMarkers } from "@/lib/deploy-markers";
import { DRAFT_NOTE, draftRepository } from "@/lib/drafts";
import { HOUR_MS } from "@/lib/obs-time";
import { reservationLabel } from "@/lib/reservation";
import { draftSearch, resourcePath } from "@/lib/routes";
import { formatMonthDayYear, formatRelative, readyMs } from "@/lib/time";
import { latestTraffic, trafficSeries, trafficValue, type TrafficPoint } from "@/lib/traffic";
import { useTimePreferences } from "@/lib/useTimePreferences";

import { objectsLabel, sizeLabel } from "./bucket-row";
import { rowStatus } from "./row-status";
import type { BucketUsages } from "./useBucketUsage";
import { isDraftRow, regionNames, replicasLabel, rowName, type EnvCell, type ListRow } from "./table";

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
	reservationsFailed: boolean;
	traffic: TrafficCellValues;
	buckets: BucketUsages;
	/** Whether the rows' current deployments are still loading, which the version and deployed columns read. */
	deploymentsLoading: boolean;
}

/** The cell values every group of the resources page shares. */
export type SharedCellValues = Omit<ResourceCellValues, "traffic" | "buckets" | "deploymentsLoading">;

/** The cell values a group supplies; its table adds whether the deployments loaded. */
export type GroupCellValues = Omit<ResourceCellValues, "deploymentsLoading">;

/** The cell values of rows that show no traffic, such as jobs and buckets. */
export function plainCells(base: SharedCellValues, buckets: BucketUsages): GroupCellValues {
	return { ...base, traffic: { points: [], deploys: new Map(), loading: false, failed: false }, buckets };
}

export const ResourceCellContext = createContext<ResourceCellValues | null>(null);

export function useCells(): ResourceCellValues {
	const ctx = use(ResourceCellContext);
	if (ctx === null) throw new Error("ResourceCellContext provider missing");
	return ctx;
}

/** The selected environment's cell of a row. */
function useActiveCell(row: ListRow): EnvCell | undefined {
	const { active } = useCells();
	if (isDraftRow(row) || active === undefined) return undefined;
	return row.cells.get(active.id);
}

export function StatusCell({ row, lastRun }: { row: ListRow; lastRun?: JobRun | undefined }) {
	const { nowMs, active } = useCells();
	const cell = useActiveCell(row);
	if (isDraftRow(row)) return <StatusBadge glyph="draft" label="Draft" />;
	const style = active === undefined ? undefined : rowStatus(row.resource, active.id, lastRun);
	if (cell === undefined || style === undefined) return <span className="text-fg4">—</span>;
	const { label } = style;
	const tip = [
		cell.note,
		cell.deployedMs === 0 ? "" : `Deployed ${formatRelative(cell.deployedMs, nowMs, { past: true })}`,
	].filter((s) => s !== "");
	const content = <StatusBadge {...style} />;
	if (tip.length === 0) return content;
	return (
		<Tooltip>
			<TooltipTrigger
				render={<button type="button" aria-label={`${label}. ${tip.join(". ")}`} />}
				className="max-w-full min-w-0 rounded-sm text-left outline-none focus-visible:ring-2 focus-visible:ring-ring"
			>
				{content}
			</TooltipTrigger>
			<TooltipContent>
				{tip.map((line) => (
					<div key={line}>{line}</div>
				))}
			</TooltipContent>
		</Tooltip>
	);
}

/** The image a row deploys; a draft from a repository shows the repository. */
export function ImageCell({ row }: { row: ListRow }) {
	if (isDraftRow(row)) {
		if (row.draft.type === "bucket") return <Mono text={null} />;
		return draftRepository(row.draft) === undefined ? <ImageRef image={row.draft.image} /> : <Mono text={row.image} />;
	}
	return <ImageRef image={row.image} />;
}

const DASH = <span className="text-fg4">—</span>;

/** A bucket usage value: a skeleton while the usage loads, red when it failed and a muted dash for a value the bucket has none of. */
export function UsageText({ text, className, failed }: { text: string; className: string; failed: boolean }) {
	const { buckets } = useCells();
	if (failed) return <Unavailable what="usage" />;
	if (buckets.loading) return <Skeleton className="h-3 w-14" />;
	return text === "—" ? DASH : <CellText text={text} className={className} />;
}

/** A bucket's stored size and object count. */
export function BucketSizeCell({ id }: { id: string }) {
	const { buckets } = useCells();
	const usage = buckets.usage.get(id);
	return (
		<div className="flex min-w-0 flex-col gap-0.5">
			<UsageText
				text={sizeLabel(usage)}
				className="font-mono text-[12.5px] text-foreground"
				failed={buckets.sizeFailed}
			/>
			<CellText text={objectsLabel(usage)} className="text-[12px] text-fg3" />
		</div>
	);
}

/** The image a service runs, or the image or repository a draft names; a bucket runs none. */
export function VersionCell({ row }: { row: ListRow }) {
	const cell = useActiveCell(row);
	const { deploymentsLoading } = useCells();
	if (isDraftRow(row)) return <ImageCell row={row} />;
	if (deploymentsLoading && cell?.image === "") return <Skeleton className="h-3 w-24" />;
	return cell === undefined || cell.image === "" || cell.bucketRegion !== undefined ? (
		<Mono text={null} />
	) : (
		<ImageRef image={cell.image} />
	);
}

/** A job runs on a schedule and a bucket on no replicas, so neither has ready replicas to count. */
function hasNoReplicaCount(cell: EnvCell): boolean {
	return cell.schedule !== undefined || cell.bucketRegion !== undefined;
}

export function ReplicasCell({ row }: { row: ListRow }) {
	const cell = useActiveCell(row);
	if (cell === undefined || hasNoReplicaCount(cell)) return <Mono text={replicasLabel(row)} />;
	return <Mono text={`${cell.ready.toString()}/${cell.desired.toString()}`} />;
}

/** Where a row leads: a resource's page in the shown environment, or a draft's sheet over this page. */
export function rowPath(
	row: ListRow,
	orgId: string,
	workspaceId: string,
	search: string,
	env: string | undefined,
): string {
	return isDraftRow(row)
		? draftSearch(search, row.draft.id)
		: resourcePath(orgId, workspaceId, row.resource.id, { env: env ?? null });
}

export function NameCell({ row, sub }: { row: ListRow; sub?: ReactNode }) {
	const { orgId, workspaceId, active } = useCells();
	const { search } = useLocation();
	const note = isDraftRow(row) ? DRAFT_NOTE : (row.resource.description ?? "");
	return (
		<div className="flex min-w-0 flex-col gap-0.5">
			<CellText
				text={rowName(row)}
				render={<Link to={rowPath(row, orgId, workspaceId, search, active?.slug)} />}
				className="text-[14.5px] font-medium text-foreground"
			/>
			{sub ?? <CellText text={note} className="text-[12.5px] text-fg3" />}
		</div>
	);
}

export function Mono({ text }: { text: string | null }) {
	if (text === null || text === "") return <span className="text-fg4">—</span>;
	return <CellText text={text} className="font-mono text-[12px] text-fg2" />;
}

export function ReservationCell({ row, memory }: { row: ListRow; memory: boolean }) {
	const { reservations, reservationCoverage, reservationsLoading, reservationsFailed } = useCells();
	if (isDraftRow(row) || row.resource.type === ResourceType.BUCKET) return <Mono text={null} />;
	const reservation = reservations.get(row.resource.id);
	if (reservation === undefined && reservationsFailed) return <Unavailable what="reservations" />;
	if (reservation === undefined)
		return reservationsLoading ? <Skeleton className="h-3 w-20" /> : <Mono text="Not reported" />;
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

export function DeployedCell({ row }: { row: ListRow }) {
	const { nowMs, active, deploymentsLoading } = useCells();
	// A row keeps its deployments newest first.
	const last = row.deployments.find((d) => d.environmentId === active?.id);
	const deployedMs = last === undefined ? undefined : readyMs(last);
	if (deployedMs === undefined && deploymentsLoading) return <Skeleton className="h-3 w-12" />;
	return <>{deployedMs === undefined ? "—" : formatRelative(deployedMs, nowMs, { past: true })}</>;
}

export function TrafficCell({ row }: { row: ListRow }) {
	const { traffic, nowMs } = useCells();
	const noTraffic = isDraftRow(row) || row.resource.type === ResourceType.JOB;
	if (noTraffic) return <span className="text-fg3">—</span>;
	const { id } = row.resource;
	const idle = traffic.loading || traffic.failed;
	let rate: ReactNode = trafficValue(latestTraffic(traffic.points, id)?.requests, "/s");
	if (traffic.failed) rate = <Unavailable what="traffic" />;
	else if (traffic.loading) rate = "…";
	const markers = deployMarkers(traffic.deploys.get(id) ?? [], nowMs - HOUR_MS, nowMs, nowMs);
	return (
		<span className="flex items-center gap-2.5" title="Requests per second over the last hour">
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
