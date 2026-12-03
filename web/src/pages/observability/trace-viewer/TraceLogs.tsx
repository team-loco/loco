import type { SetTraceZoom } from "./useTraceZoom";
import { useTraceResources } from "./TraceColors";
import { useCallback, useMemo, useState, type CSSProperties } from "react";
import type { TraceSpan } from "@gen/loco/observability/v1/observability_pb";
import { ColumnResizeHandle } from "@/components/design/ColumnResizeHandle";
import { layoutNumber, useLayout } from "@/lib/layout";
import { descendantIds, type Zoom } from "../flame";
import type { LogRow } from "../rows";
import type { IncomingLinks, TraceSummary } from "../traces";
import { TracePlot } from "./TracePlot";
import { TraceLogPanel } from "./TraceLogPanel";
import { SpanPanel } from "./SpanPanel";
import { useTraceLogs } from "./useTraceLogs";

const parseDetailsWidth = layoutNumber(400, 0, Number.POSITIVE_INFINITY);

export function TraceLogs({
	trace,
	incoming,
	selected,
	missing,
	select,
	label,
	zoom,
	onZoom,
	highlight,
	spanTab,
	onSpanTab,
}: {
	trace: TraceSummary;
	incoming: IncomingLinks;
	selected: TraceSpan;
	missing: boolean;
	select: (span: TraceSpan) => void;
	label: (span: TraceSpan) => string;
	zoom: Zoom;
	onZoom: SetTraceZoom;
	highlight: string | null;
	spanTab: string;
	onSpanTab: (tab: string) => void;
}) {
	const [savedWidth, setDetailsWidth] = useLayout("trace.details", parseDetailsWidth);
	const [draggedWidth, setDraggedWidth] = useState<number | null>(null);
	const [containerWidth, setContainerWidth] = useState(0);
	const containerRef = useCallback((element: HTMLDivElement | null) => {
		if (element === null) return;
		const measure = () => {
			setContainerWidth(element.clientWidth);
		};
		measure();
		const observer = new ResizeObserver(measure);
		observer.observe(element);
		return () => {
			observer.disconnect();
		};
	}, []);
	const maxWidth = Math.round(containerWidth * 0.6);
	const minWidth = Math.min(320, maxWidth);
	const detailsWidth = Math.min(maxWidth, Math.max(minWidth, draggedWidth ?? savedWidth));
	const logs = useTraceLogs(trace);
	const { children } = useTraceResources();
	const [hoverSpan, setHoverSpan] = useState<string | null>(null);
	const [hoverLog, setHoverLog] = useState<LogRow | null>(null);
	const [nearLog, setNearLog] = useState<string | null>(null);
	const [opened, setOpened] = useState<LogRow | null>(null);
	const [tab, setTab] = useState("logs");
	const [collapsed, setCollapsed] = useLayout("trace.bottomCollapsed", (value) => value === true);
	const ids = useMemo(
		() => (hoverSpan === null ? new Set<string>() : descendantIds(trace, hoverSpan, children)),
		[trace, hoverSpan, children],
	);

	const highlighted = useMemo(
		() =>
			new Set(
				logs.rows
					.filter((row) => ids.has(row.entry.spanId) || row.key === hoverLog?.key || row.key === nearLog)
					.map((row) => row.key),
			),
		[logs.rows, ids, hoverLog, nearLog],
	);
	const hover = (id: string | null) => {
		if (id === hoverSpan && nearLog === null) return;
		setHoverSpan(id);
		setNearLog(null);
	};
	const atTime = (fraction: number | null) => {
		setHoverSpan(null);
		if (fraction === null) {
			setNearLog(null);
			return;
		}
		const ms = Number(trace.start) / 1_000_000 + (Number(trace.duration) / 1_000_000) * fraction;
		const nearest = logs.rows.reduce<LogRow | undefined>(
			(best, row) => (best === undefined || Math.abs(row.ts - ms) < Math.abs(best.ts - ms) ? row : best),
			undefined,
		);
		setNearLog(nearest?.key ?? null);
	};
	const open = (row: LogRow | null) => {
		setOpened(row);
		if (row === null) return;
		const span = trace.spans.find((s) => s.spanId === row.entry.spanId);
		if (span !== undefined) select(span);
		setTab("logs");
		setCollapsed(false);
	};
	return (
		<div
			ref={containerRef}
			style={{ "--trace-details-width": `${String(detailsWidth)}px` } as CSSProperties}
			className="flex min-w-0 flex-col min-[1100px]:grid min-[1100px]:min-h-0 min-[1100px]:flex-1 min-[1100px]:grid-cols-[minmax(0,1fr)_var(--trace-details-width)]"
		>
			<div className="flex min-h-0 min-w-0 flex-col">
				<div className="flex min-w-0 shrink-0 flex-col pr-5 pb-5 pl-6 min-[1100px]:min-h-0 min-[1100px]:shrink min-[1100px]:grow min-[1100px]:pb-0">
					<TracePlot
						trace={trace}
						selected={selected}
						onSelect={select}
						label={label}
						zoom={zoom}
						onZoom={onZoom}
						highlight={highlight}
						logs={logs.rows}
						highlightedLogs={highlighted}
						linkedSpan={hoverLog?.entry.spanId ?? null}
						onHoverSpan={hover}
						onHoverTime={atTime}
						onHoverLog={setHoverLog}
						onOpenLog={open}
					/>
				</div>
				<TraceLogPanel
					trace={trace}
					selected={selected}
					logs={logs}
					highlighted={highlighted}
					onHover={setHoverLog}
					opened={opened}
					onOpen={open}
					tab={tab}
					onTab={setTab}
					collapsed={collapsed}
					onCollapsed={setCollapsed}
				/>
			</div>
			<div className="relative min-h-0 min-w-0">
				<div className="pointer-events-none absolute inset-0 z-10 hidden min-[1100px]:block [&>*]:pointer-events-auto">
					<ColumnResizeHandle
						label="span details"
						className="after:inset-y-auto after:top-1/2 after:h-9 after:w-0.5 after:-translate-y-1/2 after:rounded-sm after:bg-fg4 hover:after:bg-fg4"
						width={detailsWidth}
						min={minWidth}
						max={maxWidth}
						onWidth={setDetailsWidth}
						onDrag={setDraggedWidth}
						atStart
					/>
				</div>
				<div className="h-full border-t border-line bg-panel px-5 pt-4 pb-6 min-[1100px]:overflow-auto min-[1100px]:border-t-0 min-[1100px]:border-l">
					<SpanPanel
						trace={trace}
						incoming={incoming}
						selected={selected}
						missing={missing}
						select={select}
						label={label}
						tab={spanTab}
						onTab={onSpanTab}
					/>
				</div>
			</div>
		</div>
	);
}
