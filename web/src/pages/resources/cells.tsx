import { createContext, use } from "react";
import { ImageRef } from "@/components/design/ImageRef";
import { Link, useLocation } from "react-router";
import type { Deployment, DeploymentBucket } from "@gen/loco/deployment/v1/deployment_pb";
import type { AllocationCoverage } from "@gen/loco/capacity/v1/capacity_pb";
import type { Environment } from "@gen/loco/environment/v1/environment_pb";
import { ResourceType, type ResourceReservation } from "@gen/loco/resource/v1/resource_pb";

import { CellText } from "@/components/design/DataTable";
import { DeployMarkers } from "@/components/design/DeployMarkers";
import { Skeleton } from "@/components/design/Skeleton";
import { Sparkline } from "@/components/design/Sparkline";
import { ROLLOUT_STYLE, StatusBadge, resourceStatusStyle } from "@/components/design/StatusBadge";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/design/Tooltip";
import { deploymentMessage } from "@/hooks/deployment-watch";
import { deployMarkers } from "@/lib/deploy-markers";
import { deploymentImage } from "@/lib/deployment-utils";
import { DRAFT_NOTE } from "@/lib/drafts";
import { HOUR_MS } from "@/lib/obs-time";
import { reservationLabel } from "@/lib/reservation";
import { draftSearch, resourcePath } from "@/lib/routes";
import { formatMonthDayYear, formatRelative, readyMs } from "@/lib/time";
import { latestTraffic, trafficSeries, trafficValue, type TrafficPoint } from "@/lib/traffic";
import { useTimePreferences } from "@/lib/useTimePreferences";

import { objectsLabel, sizeLabel } from "./bucket-row";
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

/** The selected environment's cell of a row. */
function useActiveCell(row: ListRow): EnvCell | undefined {
	const { active } = useCells();
	if (isDraftRow(row) || active === undefined) return undefined;
	return row.cells.get(active.id);
}

export function StatusCell({ row }: { row: ListRow }) {
	const { nowMs } = useCells();
	const cell = useActiveCell(row);
	if (isDraftRow(row)) return <StatusBadge glyph="draft" label="Draft" />;
	if (cell === undefined) return <span className="text-fg4">—</span>;
	const style = resourceStatusStyle(cell.status);
	const rollout = cell.rollout === undefined ? undefined : ROLLOUT_STYLE[cell.rollout];
	const label = rollout?.short ?? style.label;
	const tip = [
		cell.note,
		cell.deployedMs === 0 ? "" : `Deployed ${formatRelative(cell.deployedMs, nowMs, { past: true })}`,
	].filter((s) => s !== "");
	const content = <StatusBadge glyph={rollout?.glyph ?? style.glyph} label={label} />;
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
		return row.draft.edits.source === undefined ? <ImageRef image={row.draft.image} /> : <Mono text={row.image} />;
	}
	return <ImageRef image={row.image} />;
}

const DASH = <span className="text-fg4">—</span>;

/** A bucket usage value: a skeleton while the usage loads and a muted dash for a value the bucket has none of. */
export function UsageText({ text, className }: { text: string; className: string }) {
	const { buckets } = useCells();
	if (buckets.loading) return <Skeleton className="h-3 w-14" />;
	return text === "—" ? DASH : <CellText text={text} className={className} />;
}

/** A bucket's stored size and object count. */
export function BucketSizeCell({ id }: { id: string }) {
	const { buckets } = useCells();
	const usage = buckets.usage.get(id);
	return (
		<div className="flex min-w-0 flex-col gap-0.5">
			<UsageText text={sizeLabel(usage)} className="font-mono text-[12.5px] text-foreground" />
			<CellText text={objectsLabel(usage)} className="text-[12px] text-fg3" />
		</div>
	);
}

/** The image a service runs; a bucket's stored size. */
export function VersionCell({ row }: { row: ListRow }) {
	const cell = useActiveCell(row);
	if (cell?.bucketRegion !== undefined && !isDraftRow(row)) return <BucketSizeCell id={row.resource.id} />;
	return cell === undefined || cell.image === "" ? <Mono text={null} /> : <ImageRef image={cell.image} />;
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
	if (isDraftRow(row)) return <ImageCell row={row} />;
	if (last === undefined) return <span className="text-fg4">—</span>;
	const message = deploymentMessage(last);
	return (
		<div className="flex min-w-0 flex-col gap-0.5">
			<ImageRef image={deploymentImage(last)} />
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
