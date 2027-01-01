import { Code, ConnectError } from "@connectrpc/connect";
import { useQuery } from "@connectrpc/connect-query";
import { getNodeAllocations, listClusterNodes } from "@gen/loco/cluster/v1/cluster-ClusterAdminService_connectquery";
import type { AllocationConsumer, GetNodeAllocationsResponse, NodeCapacity } from "@gen/loco/cluster/v1/cluster_pb";
import { keepPreviousData } from "@tanstack/react-query";
import { functionalUpdate } from "@tanstack/react-table";
import { useHeldRead } from "@/hooks/useHeldError";
import { useShownPage } from "@/hooks/useTokenPage";
import { parseAsBoolean, parseAsString, parseAsStringLiteral, useQueryStates } from "nuqs";
import { Link } from "react-router";

import { Button } from "@/components/design/Button";
import { CellText, DataTable, useDataTable, type DataColumn } from "@/components/design/DataTable";
import { PartialError } from "@/components/design/ErrorState";
import { Section } from "@/components/design/Page";
import { Pager } from "@/components/design/Pager";
import { SearchInput } from "@/components/design/SearchInput";
import { Skeleton } from "@/components/design/Skeleton";
import { StatusBadge } from "@/components/design/StatusBadge";
import { ToggleGroup, ToggleGroupItem } from "@/components/design/ToggleGroup";
import { reservationQuantity as allocationQuantity } from "@/lib/reservation";
import { pageParser, pageRangeLabel } from "@/lib/paging";
import { resourcePath } from "@/lib/routes";
import { cn } from "@/lib/utils";
import { seriesColor } from "@/pages/observability/series-color";
import { SpanTip, SpanTipTrigger } from "@/pages/observability/trace-viewer/SpanTip";

import { allocationRects, allocationTiles, consumerLabel, consumerNamespace } from "./node-allocation";
import { NodeRuntimeSignals } from "./RuntimeSignals";
import { SystemTime } from "./shared";

const PAGE_SIZE = 10;
// GetNodeAllocationsRequest.query max_len.
const CONSUMER_QUERY_LIMIT = 200;
const PARAMS = {
	node: parseAsString.withDefault(""),
	namespace: parseAsString.withDefault(""),
	sort: parseAsStringLiteral(["name", "cpu", "memory", "pods", "resources"]),
	ascending: parseAsBoolean.withDefault(false),
	workspace: parseAsString.withDefault(""),
	metric: parseAsStringLiteral(["cpu", "memory"]).withDefault("cpu"),
	nodeQ: parseAsString.withDefault(""),
	consumerQ: parseAsString.withDefault(""),
	nodesPage: pageParser.withDefault(0),
	consumersPage: pageParser.withDefault(0),
	others: parseAsBoolean.withDefault(false),
};

function percentage(requested: bigint, allocatable: bigint | undefined, known: boolean): string {
	if (!known || allocatable === undefined) return "—";
	if (allocatable === 0n) return requested === 0n ? "0%" : "Over capacity";
	return `${Math.round((Number(requested) / Number(allocatable)) * 100)}%`;
}

function nodeColumns(known: boolean): DataColumn<NodeCapacity>[] {
	return [
		{
			id: "name",
			header: "Node",
			size: 180,
			minSize: 110,
			meta: { primary: true, grow: true },
			cell: ({ row: { original } }) => <CellText text={original.name} className="font-mono text-[12px]" />,
		},
		{
			id: "cpu",
			header: "CPU",
			size: 75,
			minSize: 65,
			meta: { align: "end", cellClassName: "font-mono text-[12px]" },
			cell: ({ row: { original } }) =>
				percentage(
					original.cpuMillicoresRequested,
					original.cpuMillicoresAllocatable,
					known && !original.capacityStale,
				),
		},
		{
			id: "memory",
			header: "Memory",
			size: 80,
			minSize: 70,
			meta: { align: "end", cellClassName: "font-mono text-[12px]" },
			cell: ({ row: { original } }) =>
				percentage(original.memoryBytesRequested, original.memoryBytesAllocatable, known && !original.capacityStale),
		},
	];
}

// A namespace a workspace runs in opens that workspace's resources on the node.
function opensNamespace(consumer: AllocationConsumer): boolean {
	return consumer.kind === "namespace";
}

function consumerTitle(namespace: string, workspace: string, plural = true): string {
	if (workspace !== "") return plural ? "Resources" : "Resource";
	if (namespace !== "") return plural ? "Pods" : "Pod";
	return plural ? "Namespaces" : "Namespace";
}

function consumerColumns(
	namespace: string,
	workspace: string,
	choose: (id: string, workspaceId?: string) => void,
	selectedMemory: boolean,
): DataColumn<AllocationConsumer>[] {
	const columns: DataColumn<AllocationConsumer>[] = [
		{
			id: "name",
			accessorFn: (consumer) => consumerLabel(consumer),
			enableSorting: true,
			header: consumerTitle(namespace, workspace, false),
			size: 160,
			minSize: 120,
			meta: { primary: true, grow: true },
			cell: ({ row: { original } }) => {
				const label = consumerLabel(original);
				if (original.kind === "resource" && original.resourceLinkAvailable)
					return (
						<CellText
							text={label}
							render={<Link to={resourcePath(original.orgId, original.workspaceId, original.id)} />}
							className="font-mono text-[12.5px]"
						/>
					);
				if (!opensNamespace(original)) return <CellText text={label} />;
				return (
					<CellText
						text={label}
						tip={consumerNamespace(original)}
						render={
							<Button
								variant="plain-link"
								className="block w-full truncate text-left"
								onClick={() => {
									choose(original.id, original.workspaceId);
								}}
							/>
						}
					/>
				);
			},
		},
		{
			id: "org",
			header: "Organization",
			size: 130,
			minSize: 90,
			meta: { hideOnMobile: true },
			cell: ({ row: { original } }) =>
				!original.orgLinkAvailable ? (
					<CellText text={original.orgName || "—"} />
				) : (
					<CellText
						text={original.orgName}
						render={<Link to={`/system/orgs/${original.orgId}`} />}
						className="text-fg3"
					/>
				),
		},
		{
			id: "resources",
			accessorFn: (consumer) => consumer.resourceCount,
			enableSorting: true,
			header: "Resources",
			size: 110,
			minSize: 100,
			meta: { hideOnMobile: true, align: "end" },
			cell: ({ row: { original } }) => original.resourceCount.toLocaleString(),
		},
		...([false, true] as const).map((memory): DataColumn<AllocationConsumer> => ({
			id: memory ? "memory" : "cpu",
			accessorFn: (consumer) => (memory ? consumer.memoryBytes : consumer.cpuMillicores),
			enableSorting: true,
			header: memory ? "Reserved memory" : "Reserved CPU",
			size: 145,
			minSize: 105,
			meta: { align: "end", cellClassName: "font-mono text-[12px]", hideOnMobile: memory !== selectedMemory },
			cell: ({ row: { original } }) =>
				allocationQuantity(memory ? original.memoryBytes : original.cpuMillicores, memory),
		})),
	];
	if (namespace !== "") return columns.filter((column) => column.id !== "org" && column.id !== "resources");
	return columns;
}

function NodeReady({ node }: { node: NodeCapacity }) {
	if (node.ready === undefined) return <StatusBadge glyph="off" label="Unknown" />;
	if (!node.ready) return <StatusBadge glyph="warn" label="Not ready" />;
	return <StatusBadge glyph="ok" label="Ready" />;
}

// A tile shows its name only where its whole line fits inside the padding: flat when wide and tall
// enough, vertical when narrow and tall. Padding is in rem and the line in px, matching the classes below.
const NAME_HORIZONTAL =
	"[@container(36px<=width<65px)_and_(height>=calc(0.25rem_+_11px))]:block [@container(width>=65px)_and_(height>=calc(0.75rem_+_12.65px))]:block";
const NAME_VERTICAL =
	"[@container(calc(0.25rem_+_11px)<=width<36px)_and_(height>=36px)]:block [@container(width<36px)]:[writing-mode:vertical-rl]";

function AllocationMap({
	data,
	choose,
	onOthers,
}: {
	data: GetNodeAllocationsResponse;
	choose: (id: string, workspaceId?: string) => void;
	onOthers: () => void;
}) {
	const tiles = allocationTiles(data);
	const total = tiles.reduce((sum, tile) => sum + tile.value, 0);
	const rects = allocationRects(tiles);
	if (rects.length === 0)
		return <p className="m-0 flex h-[270px] items-center justify-center text-[13px] text-fg3">No reservations</p>;
	return (
		<div
			className="relative h-[270px] overflow-hidden rounded-[3px] bg-background"
			aria-label="Reservation treemap"
			data-slot="allocation-treemap"
		>
			{rects.map((tile, index) => {
				const color = tile.available ? "var(--line2)" : seriesColor(index);
				const label = `${tile.name}: ${allocationQuantity(tile.value, data.memory)}, ${Math.round((tile.value / total) * 100)}%`;
				const style = {
					left: `calc(${tile.x}% + 1px)`,
					top: `calc(${tile.y}% + 1px)`,
					width: `calc(${tile.width}% - 2px)`,
					height: `calc(${tile.height}% - 2px)`,
					background: `color-mix(in oklab, ${color} 34%, var(--bg))`,
				};
				const className =
					"[container-type:size] absolute block min-w-0 overflow-hidden rounded-[3px] text-left text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring hover:shadow-[inset_0_0_0_1px_var(--fg)]";
				const consumer = tile.consumer;
				const namespace = consumer === undefined ? undefined : consumerNamespace(consumer);
				let render = <div style={style} className={className} aria-label={label} />;
				if (consumer !== undefined && opensNamespace(consumer))
					render = (
						<button
							type="button"
							style={style}
							className={className}
							aria-label={`Inspect ${label}`}
							onClick={() => {
								choose(consumer.id, consumer.workspaceId);
							}}
						/>
					);
				else if (consumer?.kind === "resource" && consumer.resourceLinkAvailable)
					render = (
						<Link
							style={style}
							className={className}
							aria-label={`Open ${label}`}
							to={resourcePath(consumer.orgId, consumer.workspaceId, consumer.id)}
						/>
					);
				else if (consumer?.kind === "other")
					render = (
						<button
							type="button"
							style={style}
							className={className}
							aria-label={`Inspect ${label}`}
							onClick={onOthers}
						/>
					);
				return (
					<SpanTipTrigger
						key={tile.id}
						entries={[{ title: tile.name, color, meta: label, detail: namespace }]}
						render={render}
					>
						<span className="flex h-full flex-col justify-between gap-0.5 overflow-hidden p-0.5 @[65px]:px-2 @[65px]:py-1.5">
							<span
								className={cn(
									"hidden min-h-0 truncate font-mono text-[10px] leading-[1.1] @[65px]:text-[11.5px]",
									NAME_HORIZONTAL,
									NAME_VERTICAL,
								)}
							>
								{tile.name}
							</span>
							{tile.height >= 22 && (
								<span className="hidden truncate font-mono text-[11px] text-fg2 @[65px]:block">
									{allocationQuantity(tile.value, data.memory)}
								</span>
							)}
						</span>
					</SpanTipTrigger>
				);
			})}
		</div>
	);
}

function AllocationPager({
	page,
	total,
	count,
	loading,
	placeholder,
	onPage,
}: {
	page: number;
	total: number;
	count: number;
	loading: boolean;
	placeholder: boolean;
	onPage: (page: number) => void;
}) {
	const label = count === 0 ? `0 of ${total}` : pageRangeLabel(page, PAGE_SIZE, total);
	const lastPage = Math.max(0, Math.ceil(total / PAGE_SIZE) - 1);
	const shown = useShownPage(page, label, placeholder);
	return (
		<Pager
			{...shown}
			total={total}
			pageSizes={[PAGE_SIZE]}
			loading={loading}
			onPrev={
				page === 0
					? null
					: () => {
							onPage(Math.min(page - 1, lastPage));
						}
			}
			onNext={
				(page + 1) * PAGE_SIZE >= total
					? null
					: () => {
							onPage(page + 1);
						}
			}
		/>
	);
}

export function ClusterNodes({ clusterId }: { clusterId: string }) {
	const [params, setParams] = useQueryStates(PARAMS, { history: "replace" });
	const consumerSort = params.sort ?? params.metric;
	const nodes = useQuery(
		listClusterNodes,
		{
			clusterId,
			query: params.nodeQ,
			page: params.nodesPage,
			memory: params.metric === "memory",
		},
		{ refetchInterval: 30_000, placeholderData: keepPreviousData },
	);
	const selected = params.node;
	const sample = nodes.data?.sample;
	const listed = nodes.data?.nodes.find((n) => n.name === selected);
	// A cluster whose agent reports no reservations, such as the control plane, lists its nodes alone.
	const unreserved = nodes.isSuccess && sample === undefined;
	const shown = [selected, params.workspace, params.namespace, params.metric, params.others].join("|");
	const inspector = useQuery(
		getNodeAllocations,
		{
			clusterId,
			node: selected,
			sampleId: sample?.id ?? "",
			workspaceId: params.workspace,
			namespace: params.namespace,
			sort: consumerSort,
			ascending: params.ascending,
			memory: params.metric === "memory",
			query: params.consumerQ,
			page: params.consumersPage,
			remainderOnly: params.others,
		},
		{
			// Polling keeps the selected node's capacity and freshness current, even off the list page.
			refetchInterval: 30_000,
			enabled: sample !== undefined,
			meta: { shown },
			// Searching, sorting and paging keep the rows; another node or namespace never borrows them.
			placeholderData: (previous, last) => (last?.meta?.["shown"] === shown ? previous : undefined),
		},
	);
	const data = inspector.data;
	const hasChartScope = selected !== "";
	const node = data?.node;
	const consumerPods =
		(data?.top.reduce((sum, consumer) => sum + consumer.pods, 0) ?? 0) + (data?.remainder?.pods ?? 0);
	const choose = (id: string, workspaceId = "") => {
		void setParams({
			namespace: workspaceId === "" ? id : "",
			workspace: workspaceId,
			sort: null,
			ascending: false,
			consumersPage: 0,
			consumerQ: "",
			others: false,
		});
	};
	const nodeTable = useDataTable("capacity-nodes", {
		data: nodes.data?.nodes ?? [],
		columns: nodeColumns(sample !== undefined && !sample.stale).filter((c) => !unreserved || c.id === "name"),
		getRowId: (item) => item.name,
	});
	const sorting = [{ id: consumerSort, desc: !params.ascending }];
	const consumerTable = useDataTable("node-consumers", {
		data: data?.consumers ?? [],
		columns: consumerColumns(params.namespace, params.workspace, choose, params.metric === "memory"),
		getRowId: (item) => item.id,
		manualSorting: true,
		state: { sorting },
		onSortingChange: (updater) => {
			const next = functionalUpdate(updater, sorting)[0];
			const sort = PARAMS.sort.parse(next?.id ?? "");
			if (sort !== null) void setParams({ sort, ascending: !next?.desc, consumersPage: 0 });
		},
	});
	const nodesError = useHeldRead(nodes);
	const inspectorError = useHeldRead(inspector);
	const changedSample = inspector.error instanceof ConnectError && inspector.error.code === Code.Aborted;
	const retryInspector = async () => {
		if (changedSample) await nodes.refetch();
		else await inspector.refetch();
	};
	return (
		<Section
			title="Nodes"
			count={nodes.data?.totalCount.toLocaleString()}
			actions={
				unreserved ? undefined : (
					<ToggleGroup
						variant="segmented"
						aria-label="Node allocation metric"
						value={[params.metric]}
						onValueChange={(values) => {
							const metric = values[0];
							if (metric === "cpu" || metric === "memory") void setParams({ metric, nodesPage: 0, consumersPage: 0 });
						}}
					>
						<ToggleGroupItem value="cpu">CPU</ToggleGroupItem>
						<ToggleGroupItem value="memory">Memory</ToggleGroupItem>
					</ToggleGroup>
				)
			}
		>
			<SpanTip />
			{nodesError !== null && (
				<div className="p-5">
					<PartialError title="Couldn’t load nodes" error={nodesError} onRetry={async () => await nodes.refetch()} />
				</div>
			)}
			<div className="grid min-w-0 grid-cols-1 xl:grid-cols-[minmax(300px,0.8fr)_minmax(0,1.2fr)]">
				<div className="min-w-0 border-b border-line xl:border-r xl:border-b-0">
					<div className="flex flex-col gap-2 p-3">
						<Button
							variant={selected === "" ? "outline" : "ghost"}
							size="sm"
							onClick={() => {
								void setParams({
									node: "",
									namespace: "",
									workspace: "",
									consumerQ: "",
									others: false,
									consumersPage: 0,
								});
							}}
						>
							All nodes
						</Button>
						<SearchInput
							aria-label="Find a node"
							placeholder="Find a node"
							value={params.nodeQ}
							onChange={(event) => {
								void setParams({ nodeQ: event.target.value, nodesPage: 0 });
							}}
							onClear={() => {
								void setParams({ nodeQ: "", nodesPage: 0 });
							}}
						/>
					</div>
					<DataTable
						table={nodeTable}
						activeRowId={selected}
						empty={
							nodes.isSuccess ? (
								<p className="m-0 px-5 py-5 text-[13px] text-fg3">
									{params.nodeQ !== "" ? "No nodes match" : "No nodes reported"}
								</p>
							) : null
						}
						label="Nodes"

						loading={nodes.isLoading}
						rowAction="open"
						rowLabel={({ original }) => `Inspect ${original.name}`}
						onRowClick={({ original }) => {
							void setParams({
								node: original.name,
								namespace: "",
								workspace: "",
								consumersPage: 0,
								consumerQ: "",
								others: false,
							});
						}}
					/>
					<AllocationPager
						page={params.nodesPage}
						total={nodes.data?.totalCount ?? 0}
						count={nodes.data?.nodes.length ?? 0}
						loading={nodes.isFetching}
						placeholder={nodes.isPlaceholderData}
						onPage={(nodesPage) => {
							void setParams({ nodesPage });
						}}
					/>
				</div>
				<div className="min-w-0 p-4" data-node={node?.name}>
					{unreserved && listed !== undefined && (
						<div className="mb-3 flex flex-wrap items-center gap-3">
							<h3 className="m-0 font-mono text-[13px] font-medium">{listed.name}</h3>
							<NodeReady node={listed} />
						</div>
					)}
					{inspector.isLoading && inspectorError === null && <Skeleton className="h-96 w-full" />}
					{inspectorError !== null && (
						<PartialError title="Couldn’t load node reservations" error={inspectorError} onRetry={retryInspector} />
					)}
					{data !== undefined && node !== undefined && (
						<>
							<div className="mb-3 flex flex-wrap items-center gap-3">
								<h3 className="m-0 font-mono text-[13px] font-medium">{node.name || "All nodes"}</h3>
								{selected !== "" && <NodeReady node={node} />}
								<span className="ml-auto font-mono text-[11.5px] text-fg3">{consumerPods.toLocaleString()} pods</span>
							</div>
							<div className="mb-2 flex flex-wrap gap-x-5 gap-y-1 font-mono text-[12px]">
								<span>
									CPU {allocationQuantity(node.cpuMillicoresRequested, false)}
									<span className="text-fg3">
										{" "}
										/{" "}
										{node.cpuMillicoresAllocatable === undefined
											? "Not reported"
											: allocationQuantity(node.cpuMillicoresAllocatable, false)}
									</span>
								</span>
								<span>
									Memory {allocationQuantity(node.memoryBytesRequested, true)}
									<span className="text-fg3">
										{" "}
										/{" "}
										{node.memoryBytesAllocatable === undefined
											? "Not reported"
											: allocationQuantity(node.memoryBytesAllocatable, true)}
									</span>
								</span>
							</div>
							<div className="mb-3 flex flex-wrap items-center gap-x-3 gap-y-1 text-[11.5px] text-fg3">
								<span className={data.sample?.stale ? "text-warn-fg" : ""}>
									{data.sample?.stale ? "Reservations stale" : "Reservations"}
								</span>
								<SystemTime ts={data.sample?.reportedAt} />
								<span className={node.capacityStale ? "text-warn-fg" : ""}>
									{node.capacityStale ? "Capacity stale" : "Capacity"}
								</span>
								<SystemTime ts={node.capacityReportedAt} />
							</div>
						</>
					)}
					{sample !== undefined && (
						<div className="mb-3 flex min-h-7 flex-wrap items-center gap-2 text-[12px]">
							<Button
								variant="plain-link"
								onClick={() => {
									choose("");
								}}
							>
								All namespaces
							</Button>
							{(params.namespace !== "" || params.workspace !== "") && (
								<>
									<span className="text-fg3">/</span>
									<span className="font-mono">{params.namespace || (data?.workspaceName ?? params.workspace)}</span>
								</>
							)}
						</div>
					)}
					{data !== undefined && node !== undefined && (
						<AllocationMap
							data={data}
							choose={choose}
							onOthers={() => {
								void setParams({
									others: true,
									consumersPage: 0,
									consumerQ: "",
								});
								document.getElementById("node-consumers")?.scrollIntoView({ block: "nearest" });
							}}
						/>
					)}
				</div>
			</div>
			{hasChartScope && (
				<div className="px-4 pb-2">
					<NodeRuntimeSignals clusterId={clusterId} nodeName={selected} />
				</div>
			)}

			{sample !== undefined && (
				<div className="border-t border-line" id="node-consumers" aria-busy={inspector.isFetching}>
					<div className="flex flex-wrap items-center justify-between gap-3 px-5 py-3">
						<h3 className="m-0 text-[13px] font-medium">
							{consumerTitle(params.namespace, params.workspace)} · {selected || "All nodes"}
							{data !== undefined && (
								<span className="ml-2 font-mono text-[11.5px] font-normal text-fg3">
									{data.totalCount.toLocaleString()}
									{data.remainderOnly ? " in remainder" : ""}
								</span>
							)}
						</h3>
						<div className="flex items-center gap-2">
							{params.others && (
								<Button
									variant="ghost"
									size="xs"
									onClick={() => {
										void setParams({ others: false, consumersPage: 0 });
									}}
								>
									Show all
								</Button>
							)}
							<SearchInput
								className="w-56 max-sm:w-full"
								aria-label="Search reservations"
								placeholder="Find reservations"
								maxLength={CONSUMER_QUERY_LIMIT}
								value={params.consumerQ}
								onChange={(event) => {
									void setParams({
										consumerQ: event.target.value,
										consumersPage: 0,
									});
								}}
								onClear={() => {
									void setParams({ consumerQ: "", consumersPage: 0 });
								}}
							/>
						</div>
					</div>
					{data !== undefined && (
						<>
							<DataTable
								table={consumerTable}
								label="Reservations"

								empty={<p className="m-0 px-5 py-5 text-[13px] text-fg3">No reservations match</p>}
							/>
							<AllocationPager
								page={params.consumersPage}
								total={data.totalCount}
								count={data.consumers.length}
								loading={inspector.isFetching}
								placeholder={inspector.isPlaceholderData}
								onPage={(consumersPage) => {
									void setParams({ consumersPage });
								}}
							/>
						</>
					)}
				</div>
			)}
		</Section>
	);
}
