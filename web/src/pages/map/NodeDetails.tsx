import type { ServiceMapIcon } from "@gen/loco/environment/v1/environment_pb";
import { ResourceType } from "@gen/loco/resource/v1/resource_pb";
import { ActivityIcon, ArrowRightIcon, FolderOpenIcon, ScrollTextIcon, WaypointsIcon } from "lucide-react";
import { Link } from "react-router";

import { Button } from "@/components/design/Button";
import { DetailFact } from "@/components/design/DetailFact";
import { ImageRef } from "@/components/design/ImageRef";
import { RegionChips } from "@/components/design/PlacementChips";
import { StatusBadge, resourceStatusStyle } from "@/components/design/StatusBadge";
import { useCurrentDeployments } from "@/hooks/useWorkspaceDeployments";
import { useEnvironments } from "@/hooks/useEnvironment";
import { useNow } from "@/hooks/useNow";
import { environmentStatus } from "@/lib/resource-status";
import { observabilityPath, resourcePath, type LineKind } from "@/lib/routes";
import { ResourceCellContext, plainCells } from "@/pages/resources/cells";
import { RowActions } from "@/pages/resources/RowActions";
import { buildRows } from "@/pages/resources/table";
import { NO_BUCKET_USAGE } from "@/pages/resources/useBucketUsage";

import { INTERNET, type Graph, type MapEdge, type MapNode } from "./graph";
import { IconPicker } from "./IconPicker";
import { nodeLabel } from "./node-kind";
import { ReferenceList, Unresolved } from "./References";
import type { MapScope } from "./useServiceMap";

const NOW_TICK_MS = 60_000;

function views(node: MapNode, { orgId, workspaceId, envSlug }: MapScope) {
	const { id, slug, type } = node.resource;
	const observe = (view: "logs" | "metrics" | "traces") =>
		observabilityPath(orgId, workspaceId, view, { env: envSlug, r: [slug] });
	const logs = { label: "Logs", icon: <ScrollTextIcon />, to: observe("logs") };
	if (type === ResourceType.BUCKET) {
		const to = resourcePath(orgId, workspaceId, id, { env: envSlug, browse: "1" });
		return [{ label: "Browse objects", icon: <FolderOpenIcon />, to }];
	}
	if (type === ResourceType.JOB) return [logs];
	return [
		logs,
		{ label: "Metrics", icon: <ActivityIcon />, to: observe("metrics") },
		{ label: "Traces", icon: <WaypointsIcon />, to: observe("traces") },
	];
}

/** What is said under a connection's name. */
function LineNote({ line, graph }: { line: MapEdge; graph: Graph }) {
	if (line.kind === "traffic")
		return line.failing && <span className="text-[12px] text-bad-fg">Most calls failing</span>;
	const target = graph.nodes.find((node) => node.id === line.to)!;
	return (
		<>
			<ReferenceList references={line.references} />
			{line.unresolved.length > 0 && <Unresolved target={target.resource.name} regions={line.unresolved} />}
		</>
	);
}

function Connections({
	title,
	none,
	lines,
	end,
	graph,
	onSelect,
}: {
	title: string;
	/** Said when there are no lines. */
	none: string;
	lines: readonly MapEdge[];
	end: "from" | "to";
	graph: Graph;
	onSelect: (id: string) => void;
}) {
	const byId = new Map(graph.nodes.map((node) => [node.id, node]));
	return (
		<section aria-label={title} className="flex flex-col gap-1.5 border-t border-line pt-2">
			<span className="text-[12px] text-fg3">{title}</span>
			{lines.length === 0 && <span className="text-[12.5px] text-fg4">{none}</span>}
			{lines.map((line) => {
				const id = line[end];
				return (
					<div key={id} className="flex flex-col gap-1">
						{id === INTERNET ? (
							<span className="text-[13px]">Internet</span>
						) : (
							<button
								type="button"
								className="max-w-full self-start text-left text-[13px] break-all underline-offset-2 hover:underline"
								onClick={() => {
									onSelect(id);
								}}
							>
								{byId.get(id)!.resource.name}
							</button>
						)}
						<LineNote line={line} graph={graph} />
					</div>
				);
			})}
		</section>
	);
}

/** The headings of a box's lines in and out, and what an empty list says. */
const CONNECTIONS = {
	variables: { into: "Read by", out: "Reads from", none: "None" },
	traffic: { into: "Called by", out: "Calls", none: "None seen" },
};

export function NodeDetails({
	node,
	graph,
	scope,
	connections,
	onSelect,
	onPickIcon,
}: {
	node: MapNode;
	graph: Graph;
	scope: MapScope;
	/** The kind of line the graph has, once its lines are read. */
	connections: LineKind | undefined;
	onSelect: (id: string) => void;
	onPickIcon?: ((id: string, icon: ServiceMapIcon) => void) | undefined;
}) {
	const { orgId, workspaceId, environmentId, envSlug } = scope;
	const { resource, status } = node;
	const { environments, active } = useEnvironments();
	const nowMs = useNow(NOW_TICK_MS).getTime();
	const deployments = useCurrentDeployments([resource], environmentId);
	const row = buildRows([resource], deployments, environments, environmentId)[0]!;
	const regions = environmentStatus(resource, environmentId)?.regions ?? [];
	// The row menu reads none of the reservations.
	const reservations = { reservations: new Map(), reservationCoverage: undefined, reservationsLoading: false };
	const cells = plainCells(
		{ orgId, workspaceId, environments, active, nowMs, creators: new Map(), ...reservations },
		NO_BUCKET_USAGE,
	);
	return (
		<>
			<div className="flex items-center gap-2">
				<span className="flex min-w-0 flex-1 flex-col">
					<span title={resource.name} className="truncate text-[13.5px] font-medium">
						{resource.name}
					</span>
					<span className="text-[11.5px] text-fg3">{nodeLabel(node)}</span>
				</span>
				<Button
					variant="ghost"
					size="icon-xs"
					aria-label={`Open ${resource.name}`}
					nativeButton={false}
					render={<Link to={resourcePath(orgId, workspaceId, resource.id, { env: envSlug })} />}
				>
					<ArrowRightIcon />
				</Button>
				<ResourceCellContext value={cells}>
					<RowActions row={row} />
				</ResourceCellContext>
			</div>
			<dl className="m-0 text-[12.5px]">
				<DetailFact term="Status">{status === undefined ? "—" : <StatusBadge {...status} />}</DetailFact>
				{row.image !== "" && (
					<DetailFact term="Image">
						<ImageRef image={row.image} />
					</DetailFact>
				)}
				{regions.length === 0 && node.regions.length > 0 && (
					<DetailFact term="Regions">
						<RegionChips regions={node.regions} />
					</DetailFact>
				)}
			</dl>
			{regions.length > 0 && (
				<ul aria-label="Regions" className="m-0 list-none rounded-control border border-line p-0">
					{regions.map((region) => (
						<li
							key={region.region}
							className="flex items-center gap-2 border-b border-line px-2.5 py-1.5 last:border-b-0"
						>
							<span className="flex-1 font-mono text-[12px]">{region.region}</span>
							<StatusBadge {...resourceStatusStyle(region.status)} />
							{resource.type === ResourceType.SERVICE && (
								<span className="text-[12px] text-fg3">
									{region.readyReplicas} of {region.desiredReplicas} replicas
								</span>
							)}
						</li>
					))}
				</ul>
			)}
			<nav aria-label="Views" className="flex flex-wrap gap-1.5">
				{views(node, scope).map((view) => (
					<Button key={view.label} variant="outline" size="xs" nativeButton={false} render={<Link to={view.to} />}>
						{view.icon}
						{view.label}
					</Button>
				))}
			</nav>
			{onPickIcon !== undefined && node.icon !== undefined && (
				<IconPicker
					value={node.icon}
					onPick={(icon) => {
						onPickIcon(node.id, icon);
					}}
				/>
			)}
			{connections !== undefined && (
				<>
					<Connections
						title={CONNECTIONS[connections].into}
						none={CONNECTIONS[connections].none}
						lines={graph.edges.filter((edge) => edge.to === node.id)}
						end="from"
						graph={graph}
						onSelect={onSelect}
					/>
					<Connections
						title={CONNECTIONS[connections].out}
						none={CONNECTIONS[connections].none}
						lines={graph.edges.filter((edge) => edge.from === node.id)}
						end="to"
						graph={graph}
						onSelect={onSelect}
					/>
				</>
			)}
		</>
	);
}
